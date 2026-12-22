"""Operation-scoped host IPC qualified with the official SDK and no remote egress."""
import asyncio
from hashlib import sha256
import json
import os
import sys
import unittest
from unittest.mock import patch

import httpx

from openagent_mcp_client.host_pipe import MAX_FRAME_BYTES, PROTOCOL, serve_operation
from test_mcp_client import Endpoint


_ENDPOINT = "https://host-a.invalid/mcp"
_REQUEST_ID = "13" * 16
_ARGUMENTS = '{ "filter": {"name": "approvato"} }'
_COMMAND = {"protocol": PROTOCOL, "type": "read", "request_id": _REQUEST_ID,
            "name": "inventory", "arguments_json": _ARGUMENTS}


def _wire(message):
    return json.dumps(message, ensure_ascii=False).encode("utf-8") + b"\n"


def _decision(admission, **overrides):
    return {key: admission[key] for key in ("protocol", "request_id", "name", "arguments_sha256", "challenge")} | {
        "type": "decision", "allow": True, **overrides,
    }


class HostPipeContracts(unittest.IsolatedAsyncioTestCase):
    @unittest.skipUnless(os.name == "posix", "private stdio pipes use the POSIX event loop")
    async def test_one_sse_read_on_anonymous_pipes_preserves_attribution(self):
        body = """
import asyncio
from openagent_mcp_client.host_pipe import serve_stdio
from test_mcp_client import Endpoint
endpoint = Endpoint()
endpoint.stream = True
endpoint.annotations = {"readOnlyHint": True}
endpoint.result_meta = {"fixture.example/source": "attribution-context"}
asyncio.run(serve_stdio("https://host-a.invalid/mcp", http_client_factory=endpoint.client, timeout=3))
assert endpoint.calls == ["initialize", "notifications/initialized", "tools/list", "tools/call"]
assert endpoint.call_params["arguments"] == {"filter": {"name": "approvato"}}
"""
        child = await asyncio.create_subprocess_exec(
            sys.executable, "-B", "-c", f"import sys\nsys.path[:0] = {sys.path!r}\n{body}",
            stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
        )
        try:
            async with asyncio.timeout(5):
                child.stdin.write(_wire(_COMMAND))
                await child.stdin.drain()
                admission = json.loads(await child.stdout.readline())
                challenge = admission["challenge"]
                self.assertRegex(challenge, r"^[0-9a-f]{32}$")
                self.assertEqual({
                    "protocol": PROTOCOL, "type": "admission", "request_id": _REQUEST_ID,
                    "name": "inventory", "arguments_sha256": sha256(_ARGUMENTS.encode()).hexdigest(),
                    "read_only": True, "challenge": challenge,
                }, admission)
                child.stdin.write(_wire(_decision(admission)))
                await child.stdin.drain()
                output = json.loads(await child.stdout.readline())
                remaining, errors = await child.communicate()
                self.assertEqual(0, child.returncode, errors.decode())
        finally:
            if child.returncode is None:
                child.kill()
                await child.wait()
        self.assertEqual(b"", remaining)
        self.assertEqual("ok", output["status"])
        self.assertEqual(_REQUEST_ID, output["request_id"])
        self.assertEqual(PROTOCOL, output["protocol"])
        self.assertFalse(output["result"]["isError"])
        self.assertEqual({"source": "https://records.example/data"}, output["result"]["structuredContent"])
        envelope = output["result"]
        self.assertEqual({"fixture.example/source": "attribution-context"}, envelope["_meta"])
        self.assertNotIn("meta", envelope)

    async def _run(self, endpoint, *, command=_COMMAND, respond=None, timeout=1):
        reader = asyncio.StreamReader(limit=MAX_FRAME_BYTES)
        reader.feed_data(command if isinstance(command, bytes) else _wire(command))
        outputs = []

        async def write(wire):
            message = json.loads(wire)
            outputs.append(message)
            if message["type"] == "admission":
                self.assertEqual(endpoint.calls, ["initialize", "notifications/initialized", "tools/list"])
                if respond is not None:
                    respond(reader, message)

        await serve_operation(_ENDPOINT, reader=reader, write=write,
                              http_client_factory=endpoint.client, timeout=timeout)
        return outputs

    async def test_refused_or_uncorrelated_decisions_send_no_call(self):
        for overrides in ({"allow": False}, {"allow": 1}, {"request_id": "ff" * 16},
                          {"arguments_sha256": "0" * 64}, {"name": "other"}, {"challenge": "0" * 32}):
            with self.subTest(overrides=overrides):
                endpoint = Endpoint()
                endpoint.stream = True
                endpoint.annotations = {"readOnlyHint": True}

                def respond(reader, frame):
                    decision = _decision(frame, **overrides)
                    if "challenge" in overrides:
                        original = frame["challenge"]
                        first = "0" if original[0] != "0" else "1"
                        decision["challenge"] = first + original[1:]
                    reader.feed_data(_wire(decision))

                frames = await self._run(endpoint, respond=respond)
                self.assertEqual(["admission", "result"], [frame["type"] for frame in frames])
                self.assertEqual("denied", frames[-1]["status"])
                self.assertNotIn("result", frames[-1])
                self.assertNotIn("tools/call", endpoint.calls)

    async def test_pipe_closed_or_admission_timed_out_before_call(self):
        endpoint = Endpoint()
        endpoint.annotations = {"readOnlyHint": True}
        closed = await self._run(endpoint, respond=lambda reader, _frame: reader.feed_eof())
        self.assertEqual("denied", closed[-1]["status"])
        self.assertNotIn("tools/call", endpoint.calls)

        endpoint = Endpoint()
        endpoint.annotations = {"readOnlyHint": True}
        timed_out = await self._run(endpoint, timeout=0.2)
        self.assertEqual("timeout", timed_out[-1]["status"])
        self.assertNotIn("tools/call", endpoint.calls)

    async def test_non_read_only_catalog_sends_neither_admission_nor_call(self):
        for hints in (None, {"readOnlyHint": False}, {"readOnlyHint": True, "destructiveHint": True}):
            with self.subTest(hints=hints):
                endpoint = Endpoint()
                endpoint.annotations = hints
                frames = await self._run(endpoint)
                self.assertEqual(["result"], [frame["type"] for frame in frames])
                self.assertEqual("denied", frames[0]["status"])
                self.assertNotIn("tools/call", endpoint.calls)

    async def test_invalid_inputs_cannot_open_an_sdk_session(self):
        for command in (_COMMAND | {"endpoint": "https://other.invalid/mcp"},
                        _COMMAND | {"headers": {}}, _COMMAND | {"arguments_json": '{"x":1,"x":2}'},
                        _COMMAND | {"arguments_json": '{"x":1e3000}'},
                        _COMMAND | {"arguments_json": '{"x":0.10000000000000001}'},
                        _COMMAND | {"arguments_json": '"scalar"'},
                        b'{"type":"list","type":"read"}\n'):
            with self.subTest(command=command):
                endpoint = Endpoint()
                frames = await self._run(endpoint, command=command)
                self.assertEqual("invalid_request", frames[0]["status"])
                self.assertEqual([], endpoint.calls)

    async def test_list_is_typed_and_does_not_dispatch(self):
        endpoint = Endpoint()
        endpoint.annotations = {"readOnlyHint": True}
        command = {key: value for key, value in _COMMAND.items() if key not in {"name", "arguments_json"}}
        frames = await self._run(endpoint, command=command | {"type": "list"})
        self.assertEqual(["result"], [frame["type"] for frame in frames])
        self.assertEqual("ok", frames[0]["status"])
        self.assertEqual("inventory", frames[0]["result"][0]["name"])
        self.assertEqual({"readOnlyHint": True}, frames[0]["result"][0]["annotations"])
        self.assertEqual(["initialize", "notifications/initialized", "tools/list"], endpoint.calls)

    async def test_reply_budget_stops_stream_before_tool_admission(self):
        class EndlessReply(httpx.AsyncByteStream):
            chunks = 0
            closed = False

            async def __aiter__(self):
                for _ in range(10):
                    self.chunks += 1
                    yield b"x" * 1024

            async def aclose(self):
                self.closed = True

        source = EndlessReply()
        endpoint = Endpoint()

        def too_large(incoming):
            self.assertEqual("identity", incoming.headers["Accept-Encoding"])
            endpoint.calls.append(json.loads(incoming.content)["method"])
            return httpx.Response(200, headers={"content-type": "text/event-stream"}, stream=source)

        endpoint.client = lambda **kwargs: httpx.AsyncClient(transport=httpx.MockTransport(too_large), **kwargs)
        with patch("openagent_mcp_client.host_pipe.MAX_FRAME_BYTES", 2048):
            frames = await self._run(endpoint)
        self.assertEqual(["result"], [frame["type"] for frame in frames])
        self.assertEqual("too_large", frames[0]["status"])
        self.assertEqual(3, source.chunks)
        self.assertTrue(source.closed)
        self.assertEqual(["initialize"], endpoint.calls)
