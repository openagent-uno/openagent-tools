"""Optional private HTTP facade for an authorized central read-tool source."""

from __future__ import annotations

from collections.abc import Awaitable, Callable, Mapping
import json
from typing import Any, Literal, TypedDict, TypeVar

from aiohttp import web

from .central_tools import CentralReadToolSource


READ_TOOL_PROTOCOL = "openagent-connectors-read-tools/v1"
MAX_ARGUMENT_BYTES = 32 * 1024
_NO_STORE = {"Cache-Control": "private, no-store"}
_Context = TypeVar("_Context")


class ReadToolDefinition(TypedDict):
    name: str
    description: str
    inputSchema: dict[str, Any]


def read_tool_definition(name: str, description: str, schema: Mapping[str, Any]) -> ReadToolDefinition:
    """A definition factory for HTTP-facing `CentralReadToolSource` instances."""
    return {"name": name, "description": description, "inputSchema": dict(schema)}


def _unique_object(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("Duplicate object member")
    return result


def _reject_constant(_value: str) -> None:
    raise ValueError("Non-JSON number")


def _failure(code: str, status: int) -> web.Response:
    return web.json_response({"error": code}, status=status, headers=_NO_STORE)


def mount_read_tool_routes(
    app: web.Application,
    prefix: str,
    source: CentralReadToolSource[_Context, ReadToolDefinition],
    *,
    authorize: Callable[[web.Request, Literal["discover", "invoke"], str | None], Awaitable[_Context]],
) -> None:
    """Expose discovery and read invocation under a host-verified context."""

    async def discover(request: web.Request) -> web.Response:
        if request.can_read_body or request.query_string:
            return _failure("invalid_request", 400)
        try:
            context = await authorize(request, "discover", None)
        except PermissionError:
            return _failure("connectors_forbidden", 403)
        items = await source.discover(context)
        return web.json_response({"protocol": READ_TOOL_PROTOCOL, "items": items}, headers=_NO_STORE)

    async def invoke(request: web.Request) -> web.Response:
        if request.query_string or request.content_type != "application/json":
            return _failure("invalid_request", 400)
        tool = request.match_info["tool"]
        if request.content_length is not None and request.content_length > MAX_ARGUMENT_BYTES:
            return _failure("request_too_large", 413)
        if not request.client_max_size or request.client_max_size > MAX_ARGUMENT_BYTES:
            request = request.clone(client_max_size=MAX_ARGUMENT_BYTES)
        try:
            body = json.loads((await request.read()).decode("utf-8"),
                              object_pairs_hook=_unique_object, parse_constant=_reject_constant)
        except web.HTTPRequestEntityTooLarge:
            return _failure("request_too_large", 413)
        except (ValueError, RecursionError):
            return _failure("invalid_request", 400)
        if not isinstance(body, dict) or set(body) != {"arguments"} or not isinstance(body["arguments"], dict):
            return _failure("invalid_request", 400)
        try:
            context = await authorize(request, "invoke", tool)
        except PermissionError:
            return _failure("connectors_forbidden", 403)
        result = await source.call_tool(tool, body["arguments"], context, mcp_errors=False)
        return web.json_response({"protocol": READ_TOOL_PROTOCOL, "result": result}, headers=_NO_STORE)

    app.router.add_get(prefix, discover, allow_head=False)
    app.router.add_post(prefix + r"/{tool:[A-Za-z0-9_-]{1,64}}", invoke)
