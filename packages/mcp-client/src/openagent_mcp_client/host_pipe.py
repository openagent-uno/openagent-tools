"""Operation-scoped MCP client for a trusted host using private pipes."""
from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator, Awaitable, Callable, Mapping
from decimal import Decimal
from functools import partial
from hashlib import sha256
import json
import math
import re
import secrets
import sys
from typing import Any

import httpx
from mcp.types import Tool

from . import MCPClientError, request


PROTOCOL = "openagent-mcp-host/v1"
MAX_FRAME_BYTES = 4 << 20
MAX_ARGUMENT_BYTES = 256 << 10
_MAX_CATALOG_TOOLS = 1024
_REQUEST_ID = re.compile(r"[0-9a-f]{32}")
_COMMAND_KEYS = {"protocol", "type", "request_id"}


class _InvalidFrame(ValueError):
    pass


def _unique_object(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise _InvalidFrame("Repeated key in host pipe JSON")
        result[key] = value
    return result


def _invalid_constant(_: str) -> None:
    raise _InvalidFrame("Non-finite number in host pipe JSON")


def _wire_float(text: str) -> float:
    value = float(text)
    if not math.isfinite(value) or Decimal(repr(value)) != Decimal(text):
        raise _InvalidFrame("Host pipe number would change on the SDK wire")
    return value


def _json_object(text: str) -> dict[str, Any]:
    try:
        value = json.loads(text, object_pairs_hook=_unique_object, parse_constant=_invalid_constant,
                           parse_float=_wire_float)
        if not isinstance(value, dict):
            raise _InvalidFrame("Host pipe JSON must be an object")
        # Reject unpaired surrogate escapes before passing arguments to the SDK.
        json.dumps(value, ensure_ascii=False).encode("utf-8")
    except (ArithmeticError, ValueError, RecursionError) as error:
        raise _InvalidFrame("Invalid host pipe JSON") from error
    return value


async def _read_frame(reader: asyncio.StreamReader) -> dict[str, Any]:
    try:
        wire = await reader.readuntil(b"\n")
        if len(wire) > MAX_FRAME_BYTES:
            raise _InvalidFrame("Host pipe frame exceeds its limit")
        return _json_object(wire.decode("utf-8"))
    except (UnicodeError, asyncio.IncompleteReadError, asyncio.LimitOverrunError) as error:
        raise _InvalidFrame("Incomplete or oversized host pipe frame") from error


def _wire(frame: dict[str, Any]) -> bytes:
    return json.dumps(frame, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode("utf-8") + b"\n"


class _ReplyBudget:
    def __init__(self, deadline: asyncio.Timeout) -> None:
        self.deadline = deadline
        self.remaining = MAX_FRAME_BYTES
        self.failure: str | None = None

    def rejection(self, status: str, incoming: httpx.Request) -> httpx.ReadError:
        if self.failure is None:
            self.failure = status
            # The SDK may still be awaiting a JSON-RPC response on its session
            # task after the HTTP reader stops. End that wait immediately.
            if not self.deadline.expired():
                self.deadline.reschedule(asyncio.get_running_loop().time())
        return httpx.ReadError("MCP response violated the host pipe limits", request=incoming)

    def consume(self, chunk: bytes, incoming: httpx.Request) -> None:
        self.remaining -= len(chunk)
        if self.remaining < 0:
            raise self.rejection("too_large", incoming)

    async def limit(self, response: httpx.Response) -> None:
        # Use the established SDK parser on an identity-encoded stream. The
        # budget applies before buffering JSON or an individual SSE event.
        encoding = response.headers.get("content-encoding", "").strip().lower()
        if encoding not in {"", "identity"}:
            await response.aclose()
            raise self.rejection("unavailable", response.request)
        if response.is_stream_consumed:
            self.consume(response.content, response.request)
        else:
            response.stream = _LimitedBody(response, self)

    def client(self, factory: Callable[..., httpx.AsyncClient], **kwargs: Any) -> httpx.AsyncClient:
        client = factory(**kwargs)
        client.headers["Accept-Encoding"] = "identity"
        client.event_hooks["response"].insert(0, self.limit)
        return client


class _LimitedBody(httpx.AsyncByteStream):
    def __init__(self, response: httpx.Response, budget: _ReplyBudget) -> None:
        self.stream = response.stream
        self.request = response.request
        self.budget = budget

    async def __aiter__(self) -> AsyncIterator[bytes]:
        async for chunk in self.stream:
            self.budget.consume(chunk, self.request)
            yield chunk

    async def aclose(self) -> None:
        await self.stream.aclose()


def _command(frame: dict[str, Any]) -> tuple[str, str]:
    operation = frame.get("type")
    request_id = frame.get("request_id")
    if frame.get("protocol") != PROTOCOL or not isinstance(request_id, str) or not _REQUEST_ID.fullmatch(request_id):
        raise _InvalidFrame("Invalid host pipe protocol or request ID")
    if operation == "list" and frame.keys() == _COMMAND_KEYS:
        return request_id, operation
    if operation == "read" and frame.keys() == _COMMAND_KEYS | {"name", "arguments_json"}:
        return request_id, operation
    raise _InvalidFrame("Invalid host pipe operation")


def _read_options(frame: dict[str, Any]) -> tuple[str, dict[str, Any], str]:
    name = frame["name"]
    serialized = frame["arguments_json"]
    if not isinstance(name, str) or not name or len(name.encode("utf-8")) > 256 or not isinstance(serialized, str):
        raise _InvalidFrame("Invalid host pipe tool or arguments")
    raw = serialized.encode("utf-8")
    if len(raw) > MAX_ARGUMENT_BYTES:
        raise _InvalidFrame("Tool arguments exceed the host pipe limit")
    return name, _json_object(serialized), sha256(raw).hexdigest()


async def serve_operation(
    endpoint: str,
    *,
    reader: asyncio.StreamReader,
    write: Callable[[bytes], Awaitable[None]],
    http_client_factory: Callable[..., httpx.AsyncClient],
    timeout: float = 35,
) -> None:
    """Serve one list or host-admitted read over a private bidirectional pipe.

    The supervisor supplies the reviewed endpoint and its network-bound SDK
    factory out of band. Pipe input carries no credentials or network targets.
    """
    if isinstance(timeout, bool) or not math.isfinite(timeout) or timeout <= 0:
        raise ValueError("A finite positive host pipe deadline is required")
    request_id = None
    status = "ok"
    result = None
    budget = None
    try:
        async with asyncio.timeout(timeout) as deadline:
            frame = await _read_frame(reader)
            request_id, operation = _command(frame)
            budget = _ReplyBudget(deadline)
            client = partial(budget.client, http_client_factory)
            if operation == "list":
                result = await request(endpoint, operation="list", include_annotations=True,
                                       max_catalog_tools=_MAX_CATALOG_TOOLS, http_client_factory=client,
                                       timeout=timeout)
            else:
                name, arguments, digest = _read_options(frame)

                async def admit(tool: Tool, _arguments: Mapping[str, Any]) -> None:
                    hints = tool.annotations
                    if hints is None or hints.readOnlyHint is not True or hints.destructiveHint is True:
                        raise PermissionError("MCP tool did not declare a read-only operation")
                    if budget.failure is not None:
                        raise PermissionError("MCP response exceeded the transport policy")
                    correlation = {"protocol": PROTOCOL, "request_id": request_id,
                                   "name": name, "arguments_sha256": digest,
                                   "challenge": secrets.token_hex(16)}
                    await write(_wire({**correlation, "type": "admission", "read_only": True}))
                    try:
                        decision = await _read_frame(reader)
                    except _InvalidFrame as error:
                        raise PermissionError("Host pipe decision is unavailable") from error
                    if (budget.failure is not None or decision.get("allow") is not True
                            or decision != {**correlation, "type": "decision", "allow": True}):
                        raise PermissionError("Host pipe read was not admitted")

                result = await request(endpoint, operation="call", name=name, arguments=arguments,
                                       admit_call=admit, max_catalog_tools=_MAX_CATALOG_TOOLS, wire_result=True,
                                       http_client_factory=client, timeout=timeout)
                if result["isError"]:
                    status = "tool_error"
    except _InvalidFrame:
        status = "invalid_request"
    except PermissionError:
        status = "denied"
    except MCPClientError:
        status = "unavailable"
    except TimeoutError:
        status = "timeout"

    if budget is not None and budget.failure is not None:
        status = budget.failure
        result = None
    reply = {"protocol": PROTOCOL, "type": "result", "request_id": request_id, "status": status}
    if result is not None:
        try:
            output = _wire({**reply, "result": result})
        except (ValueError, RecursionError):
            reply["status"] = "unavailable"
        else:
            if len(output) <= MAX_FRAME_BYTES:
                await write(output)
                return
            reply["status"] = "too_large"
    await write(_wire(reply))


async def serve_stdio(
    endpoint: str,
    *,
    http_client_factory: Callable[..., httpx.AsyncClient],
    timeout: float = 35,
) -> None:
    """Run on a supervisor-owned child process with POSIX stdin/stdout pipes."""
    reader = asyncio.StreamReader(limit=MAX_FRAME_BYTES)
    protocol = asyncio.StreamReaderProtocol(reader)
    transport, _ = await asyncio.get_running_loop().connect_read_pipe(lambda: protocol, sys.stdin.buffer)

    def flush(wire: bytes) -> None:
        sys.stdout.buffer.write(wire)
        sys.stdout.buffer.flush()

    async def write(wire: bytes) -> None:
        await asyncio.to_thread(flush, wire)

    try:
        await serve_operation(endpoint, reader=reader, write=write, timeout=timeout,
                              http_client_factory=http_client_factory)
    finally:
        transport.close()
