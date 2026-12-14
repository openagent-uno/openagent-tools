import json
import os
import unittest
from unittest.mock import patch
from datetime import datetime, timezone

from aiohttp import web
from aiohttp.test_utils import TestServer

from openagent_web import WEB_TOOLS, WebScope, WebSource


class WebSourceTest(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.requests = []
        self.scope = WebScope("tenant", "principal", "conversation")

        async def handle(request):
            body = await request.json()
            self.requests.append((request.path, body))
            if body["args"].get("query") == "revoked":
                self.scope = None
            if body["args"].get("url") == "https://example.org/refused":
                return web.json_response({"error": "source_refused"}, status=502)
            if body["args"].get("query") == "edition":
                return web.json_response({"result": {"results": [{"title": "2018 edition"}],
                                                     "searchedOnUtc": "2018-01-01"}})
            if body["args"].get("query") == "redirect":
                raise web.HTTPFound("/unexpected")
            return web.json_response({"result": {
                "text": "public", "attachment": {"mimeType": "application/pdf", "data": "binary"},
            }})

        async def scope(_):
            return self.scope

        app = web.Application()
        app.router.add_post("/v1/{route}", handle)
        server = TestServer(app)
        await server.start_server()
        self.addAsyncCleanup(server.close)
        self.config = {"OPENAGENT_WEB_URL": str(server.make_url("/")), "OPENAGENT_WEB_TOKEN": "x" * 40}
        self.enterContext(patch.dict(os.environ, self.config))
        self.create = lambda: WebSource(resolve_scope=scope, definition_factory=lambda name, *_: name)
        self.source = self.create()

    async def test_routes_are_bound_to_identity_and_binary_stays_out_of_history(self):
        self.assertEqual(await self.source.discover(None), WEB_TOOLS)
        for name, args, path in [
            ("web_fetch", {"url": "https://example.org"}, "read"),
            ("web_search", {"query": "test"}, "search"),
            ("web_images", {"query": "test"}, "search"),
            ("web_browser", {"action": "read"}, "browser"),
        ]:
            value = await self.source.call_tool(name, args, None)
            self.assertEqual(value, {"untrusted": True, "text": "public", "mediaType": "application/pdf"})
            self.assertEqual(self.requests[-1][0], "/v1/" + path)
            self.assertNotIn("conversation", json.dumps(self.requests[-1]))
            self.assertEqual(self.requests[-1][1]["session"], self.scope.wire()["session"])
        self.assertEqual([r[1]["args"].get("kind") for r in self.requests], [None, "web", "images", None])

    async def test_unsupported_or_operator_calls_never_sent(self):
        for name, args in [("other", {}), ("web_browser", {"action": "resume"}),
                           ("web_browser", {"action": "screenshot"})]:
            with self.assertRaises(PermissionError):
                await self.source.call_tool(name, args, None)
        self.assertFalse(self.requests)

    async def test_revocation_during_io_blocks_publication_and_discovery(self):
        with self.assertRaises(PermissionError):
            await self.source.call_tool("web_search", {"query": "revoked"}, None)
        self.assertFalse(await self.source.discover(None))
        with self.assertRaises(PermissionError):
            await self.source.call_tool("web_search", {"query": "again"}, None)
        self.assertEqual(len(self.requests), 1)

    async def test_reject_redirects_and_untrusted_origins(self):
        result = await self.source.call_tool("web_search", {"query": "redirect"}, None)
        self.assertEqual(result, {"untrusted": True, "error": "web_unavailable"})
        for origin in ("http://external.example", "https://user@example.org", "https://example.org/path"):
            with patch.dict(os.environ, OPENAGENT_WEB_URL=origin), self.assertRaises(ValueError):
                self.create()

    async def test_search_date_is_separate_from_edition_and_publication_date(self):
        before = datetime.now(timezone.utc).date().isoformat()
        result = await self.source.call_tool("web_search", {"query": "edition"}, None)
        self.assertIn(result["searchedOnUtc"], (before, datetime.now(timezone.utc).date().isoformat()))
        self.assertEqual(result["results"][0]["title"], "2018 edition")
        self.assertIn("snippets only", result["evidence"])

    async def test_access_refusal_is_explicit_and_never_retried(self):
        result = await self.source.call_tool("web_fetch", {"url": "https://example.org/refused"}, None)
        self.assertEqual(result["error"], "source_refused")
        self.assertIn("another authoritative public source", result["guidance"])
        self.assertNotIn("text", result)
        self.assertEqual(len(self.requests), 1)
