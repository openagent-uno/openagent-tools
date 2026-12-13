"""Private HTTP hosts use the same read-tool binding as Python hosts."""

import json
import unittest

from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from openagent_connectors import (
    CentralConnectorClient,
    CentralReadToolSource,
    CentralRecipient,
    CentralToolConnection,
    CentralToolScope,
)
from openagent_connectors.aiohttp_tools import (
    MAX_ARGUMENT_BYTES,
    READ_TOOL_PROTOCOL,
    mount_read_tool_routes,
    read_tool_definition,
)
from test_central_connector_python import Runner, connection


class CentralConnectorHTTPTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.owner = CentralRecipient("tenant", "owner")
        self.other = CentralRecipient("tenant", "other")
        self.broker = CentralConnectorClient(
            "test-runner", identity_file="unused", product="host", name="Fixture",
            origin="https://fixture.invalid", trust_keys_file="unused",
        )
        self.runner = Runner(self.owner)
        self.broker._runner = self.runner
        self.grants = [CentralToolConnection(connection(self.owner))]
        self.authorized_calls = []

        async def resolve(recipient):
            return CentralToolScope(recipient, tuple(self.grants))

        async def authorize(request, operation, tool):
            proof = request.headers.get("Authorization")
            if proof not in {"Bearer owner-fixture", "Bearer other-fixture"}:
                raise PermissionError
            body = await request.read()
            self.authorized_calls.append((operation, tool, body))
            return self.owner if proof == "Bearer owner-fixture" else self.other

        source = CentralReadToolSource(self.broker, resolve=resolve, definition_factory=read_tool_definition)
        app = web.Application()
        mount_read_tool_routes(app, "/read-tools", source, authorize=authorize)
        self.http = TestClient(TestServer(app))
        await self.http.start_server()
        self.addAsyncCleanup(self.http.close)

    async def discover(self, owner=True):
        headers = {"Authorization": "Bearer owner-fixture" if owner else "Bearer other-fixture"}
        response = await self.http.get("/read-tools", headers=headers)
        self.assertEqual(response.status, 200)
        self.assertEqual(response.headers["Cache-Control"], "private, no-store")
        document = await response.json()
        self.assertEqual(document["protocol"], READ_TOOL_PROTOCOL)
        return document["items"]

    async def test_discovery_and_invocation_enforce_current_owner_and_grant(self):
        tools = await self.discover()
        self.assertEqual(len(tools), 1)
        self.assertEqual(await self.discover(owner=False), [])
        tool = tools[0]
        self.assertNotIn("account-one", tool["name"])
        self.assertNotIn("connection_id", tool["inputSchema"]["properties"])
        path = "/read-tools/" + tool["name"]
        args = {"arguments": {}}
        other = await self.http.post(path, json=args, headers={"Authorization": "Bearer other-fixture"})
        self.assertEqual(await other.json(), {"protocol": READ_TOOL_PROTOCOL, "result": {"error": "invocation_not_admitted"}})
        self.assertFalse(any(method == "central.invoke" for method, _ in self.runner.calls))

        own_headers = {"Authorization": "Bearer owner-fixture"}
        own = await self.http.post(path, json=args, headers=own_headers)
        self.assertEqual(own.headers["Cache-Control"], "private, no-store")
        self.assertEqual(await own.json(), {"protocol": READ_TOOL_PROTOCOL, "result": {"items": [1]}})
        self.assertEqual(self.authorized_calls[-1][:2], ("invoke", tool["name"]))
        self.assertEqual(json.loads(self.authorized_calls[-1][2]), args)

        self.runner.on_invoke = self.grants.clear
        revoked = await self.http.post(path, json=args, headers=own_headers)
        self.assertEqual(await revoked.json(), {"protocol": READ_TOOL_PROTOCOL, "result": {"error": "invocation_not_admitted"}})

    async def test_http_rejects_untrusted_envelopes_and_bounds_a_streamed_request(self):
        unauthorized = await self.http.get("/read-tools")
        self.assertEqual(unauthorized.status, 403)
        self.assertEqual(unauthorized.headers["Cache-Control"], "private, no-store")
        headers = {"Authorization": "Bearer owner-fixture", "Content-Type": "application/json"}
        for invalid in (b'{"arguments":{},"recipient":"other"}', b'{"arguments":[], "arguments":{}}',
                        b'{"arguments":{"x":NaN}}', b'{"arguments":[]}', b'\xff'):
            with self.subTest(invalid=invalid):
                response = await self.http.post("/read-tools/read", data=invalid, headers=headers)
                self.assertEqual(response.status, 400)

        async def oversized():
            yield b'{"arguments":{"query":"'
            yield b'x' * MAX_ARGUMENT_BYTES
            yield b'"}}'

        response = await self.http.post("/read-tools/read", data=oversized(), headers=headers)
        self.assertEqual(response.status, 413)
        self.assertEqual(response.headers["Cache-Control"], "private, no-store")
        self.assertEqual(self.authorized_calls, [])
