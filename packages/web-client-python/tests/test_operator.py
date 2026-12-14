from hashlib import sha256
import json
import os
import unittest
from unittest.mock import patch

from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from openagent_web import WebScope
from openagent_web.operator import mount_operator


class OperatorTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.calls = []
        self.lookups = []
        self.allowed = WebScope("tenant", "subject", "conversation")

        async def service(request):
            self.calls.append((request.headers["Authorization"], await request.json()))
            return web.json_response({"result": {"state": "takeover"}, "untrusted": True})

        async def authorize(request, digest):
            self.lookups.append(digest)
            if not self.allowed or (request.headers.get("Revoke") and self.calls):
                raise web.HTTPForbidden()
            return self.allowed

        endpoint = web.Application()
        endpoint.router.add_post("/v1/operator", service)
        self.service = TestServer(endpoint)
        await self.service.start_server()
        self.addAsyncCleanup(self.service.close)
        self.config = {
            "OPENAGENT_WEB_URL": str(self.service.make_url("/")).rstrip("/"),
            "OPENAGENT_WEB_TOKEN": "agent" * 8, "OPENAGENT_WEB_OPERATOR_TOKEN": "operator" * 6,
        }
        self.enterContext(patch.dict(os.environ, self.config))
        host = web.Application()
        mount_operator(host, "/control", authorize=authorize)
        self.client = TestClient(TestServer(host))
        await self.client.start_server()
        self.addAsyncCleanup(self.client.close)

    async def test_operator_proof_is_bound_to_body_and_session_twice(self):
        command = {"action": "fill", "ref": "field", "value": "private-input"}
        body = json.dumps(command).encode()
        reply = await self.client.post("/control", data=body, headers={"Content-Type": "application/json"})
        self.assertEqual(reply.status, 200)
        self.assertEqual(reply.headers["Cache-Control"], "private, no-store")
        self.assertEqual(await reply.json(), {"result": {"state": "takeover"}, "untrusted": True})
        self.assertEqual(self.lookups, [sha256(body).hexdigest()] * 2)
        self.assertEqual(self.calls, [("Bearer " + self.config["OPENAGENT_WEB_OPERATOR_TOKEN"],
                                      {**self.allowed.wire(), "args": command})])

    async def test_no_navigation_identity_overrides_or_unchecked_disclosure(self):
        for command in ({"action": "open"}, {"action": "read", "session": "other"},
                        {"action": "read", "url": "https://example.invalid"}, {"action": "fill", "value": {}}):
            self.assertEqual((await self.client.post("/control", json=command)).status, 400)
        self.assertEqual((await self.client.post("/control?scope=other", json={"action": "read"})).status, 400)
        owner = self.allowed
        self.allowed = None
        self.assertEqual((await self.client.post("/control", json={"action": "read"})).status, 403)
        self.assertEqual(self.calls, [])
        self.allowed = owner
        revoked = await self.client.post("/control", json={"action": "read"}, headers={"Revoke": "1"})
        self.assertEqual(revoked.status, 403)
        self.assertEqual(len(self.calls), 1)
        self.assertNotIn("takeover", await revoked.text())

    def test_no_operator_without_separate_credential_or_trusted_origin(self):
        for config in ({"OPENAGENT_WEB_OPERATOR_TOKEN": self.config["OPENAGENT_WEB_TOKEN"]},
                       {"OPENAGENT_WEB_URL": "http://untrusted.svc.cluster.local"}):
            with patch.dict(os.environ, config), self.assertRaises(ValueError):
                mount_operator(web.Application(), "/control", authorize=None)
        with patch.dict(os.environ, {"OPENAGENT_WEB_OPERATOR_TOKEN": ""}):
            app = web.Application()
            mount_operator(app, "/control", authorize=None)
            self.assertEqual(len(app.router.routes()), 0)
