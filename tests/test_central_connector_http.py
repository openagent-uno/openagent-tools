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
from openagent_connectors.accounts import CentralAccountManager
from openagent_connectors.aiohttp_accounts import mount_account_routes
from openagent_connectors.aiohttp_tools import (
    MAX_ARGUMENT_BYTES,
    READ_TOOL_PROTOCOL,
    mount_read_tool_routes,
    read_tool_definition,
)
from test_central_connector_python import CONTRACT, MemoryStore, Runner, connection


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

    async def test_resource_setup_is_opt_in_and_host_authorized(self):
        manager = CentralAccountManager(self.broker, MemoryStore(), lambda owner: CentralRecipient("tenant", owner))
        config_calls = []

        async def authorize(request, operation, catalog):
            if request.headers.get("Authorization") != "Bearer owner-fixture":
                raise PermissionError
            self.assertIn(operation, {"resource-input", "begin"})
            self.assertEqual(catalog, "fixture")
            return "owner"

        async def setup(request, owner, catalog):
            body = await request.json()
            if body != {"selection": "selected-resource"}:
                raise PermissionError
            config_calls.append((owner, catalog))
            return {"resource_id": body["selection"]}

        default_app = web.Application()
        mount_account_routes(default_app, "/default-accounts", manager, authorize=authorize)
        default_browser = TestClient(TestServer(default_app))
        await default_browser.start_server()
        self.addAsyncCleanup(default_browser.close)

        app = web.Application()
        mount_account_routes(app, "/configured-accounts", manager, authorize=authorize, setup_config=setup)
        browser = TestClient(TestServer(app))
        await browser.start_server()
        self.addAsyncCleanup(browser.close)
        status = "/configured-accounts/fixture/resource-input"
        begin = "/configured-accounts/fixture/begin"
        headers = {"Authorization": "Bearer owner-fixture"}
        self.assertEqual((await default_browser.get("/default-accounts/fixture/resource-input", headers=headers)).status, 404)
        self.assertEqual((await browser.get(status)).status, 403)
        self.assertEqual((await browser.post(begin, json={"selection": "selected-resource"})).status, 403)
        self.assertEqual(config_calls, [])
        self.assertFalse(any(method == "central.resource_input" for method, _ in self.runner.calls))

        metadata = await browser.get(status, headers=headers)
        self.assertEqual(metadata.status, 200)
        self.assertEqual(metadata.headers["Cache-Control"], "private, no-store")
        self.assertEqual(await metadata.json(), {
            "input": {"key": "resource_id", "label": "Resource identifier", "max_length": 36},
        })
        self.assertIn(("central.resource_input", {
            "catalog_id": "fixture", "contract_sha256": CONTRACT, "recipient": self.owner.to_wire(),
        }), self.runner.calls)
        self.assertEqual((await browser.post(begin, json={"selection": "invalid"}, headers=headers)).status, 403)
        response = await browser.post(begin, json={"selection": "selected-resource"}, headers=headers)
        self.assertEqual(response.status, 200)
        self.assertEqual(config_calls, [("owner", "fixture")])
        create, = [params for method, params in self.runner.calls if method == "central.create"]
        self.assertEqual(create["config"], {"resource_id": "selected-resource"})
        self.assertEqual(create["recipient"], self.owner.to_wire())
