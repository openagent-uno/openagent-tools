"""Human-only controls for a browser session registered by an authorized host."""

from hashlib import sha256
import json
import os
import re
from urllib.parse import urlsplit

from aiohttp import web

from . import WebScope, _configuration, _post


def mount_operator(app, path, *, authorize, private_origin=None):
    """Authorize the signed request and its audience again before returning any data."""
    token = os.getenv("OPENAGENT_WEB_OPERATOR_TOKEN", "")
    if not token:
        return
    url, agent_token = _configuration() or ("", "")
    origin = urlsplit(url)
    if (not agent_token or not re.fullmatch(r"[!-~]{32,256}", token) or token == agent_token
            or (origin.scheme != "https" and origin.hostname not in {"127.0.0.1", "localhost", "::1"}
                and url != private_origin)):
        raise ValueError("Operator access requires a trusted origin and a separate credential")

    async def operate(request):
        body = await request.read()
        if request.query or request.content_type != "application/json" or not 0 < len(body) <= 8192:
            raise web.HTTPBadRequest()
        digest = sha256(body).hexdigest()
        scope = await authorize(request, digest)
        if not isinstance(scope, WebScope):
            raise PermissionError("Browser control denied")
        try:
            args = json.loads(body)
        except ValueError:
            raise web.HTTPBadRequest() from None
        if (not isinstance(args, dict) or set(args) - {"action", "ref", "direction", "value"}
                or any(not isinstance(value, str) for value in args.values())
                or args.get("action") not in ("takeover", "read", "screenshot", "click", "fill",
                                              "select", "scroll", "resume", "close")):
            return web.json_response({"error": "invalid_request"}, status=400)
        result = await _post(url, token, "operator", scope, args)
        if await authorize(request, digest) != scope:
            raise PermissionError("Browser control revoked")
        headers = {"Cache-Control": "private, no-store"}
        if "error" in result:
            return web.json_response({"error": result["error"]}, headers=headers, status=409)
        return web.json_response({"result": result, "untrusted": True}, headers=headers)

    app.router.add_post(path, operate)
