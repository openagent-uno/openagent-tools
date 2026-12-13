"""Optional private HTTP facade for hosts with an authenticated product API."""
from __future__ import annotations

from collections.abc import Awaitable, Callable, Mapping
from typing import Any

from aiohttp import web

from .accounts import CentralAccountManager
from .runner import ConnectorError


def mount_account_routes(app: web.Application, prefix: str, manager: CentralAccountManager | None, *,
                         authorize: Callable[[web.Request, str, str | None], Awaitable[str]],
                         setup_config: Callable[[web.Request, str, str], Awaitable[Mapping[str, Any] | None]]
                         | None = None) -> None:
    """Mount account operations using the host's request-bound principal.

    An optional host-supplied setup callback admits enrollment inputs after
    authorization. This facade does not interpret the request body itself.
    """
    no_store = {"Cache-Control": "private, no-store"}

    async def handle(request: web.Request) -> web.Response:
        operation = request.match_info.route.name.removeprefix("connector-account-")
        catalog_id = request.match_info.get("catalog")
        try:
            owner = await authorize(request, operation, catalog_id)
            if operation == "list":
                return web.json_response(
                    {"enabled": manager is not None, "items": await manager.list(owner) if manager else []},
                    headers=no_store,
                )
            if manager is None:
                return web.json_response({"error": "connectors_unavailable"}, status=503, headers=no_store)
            if catalog_id is None:
                raise ConnectorError("connection_not_found")
            if operation == "resource-input":
                return web.json_response({"input": await manager.resource_input(owner, catalog_id)}, headers=no_store)
            if operation == "begin":
                if setup_config is None:
                    item = await manager.begin(owner, catalog_id)
                else:
                    config = await setup_config(request, owner, catalog_id)
                    item = await manager.begin(owner, catalog_id, config=config)
            elif operation == "poll":
                item = await manager.poll(owner, catalog_id)
            else:
                await manager.disconnect(owner, catalog_id)
                return web.Response(status=204, headers=no_store)
            return web.json_response(item, headers=no_store)
        except PermissionError:
            return web.json_response({"error": "connectors_forbidden"}, status=403, headers=no_store)
        except ConnectorError as exc:
            status = {"connection_not_found": 404, "connection_not_admitted": 409,
                      "authorization_not_ready": 409, "authorization_expired": 409,
                      "connection_not_ready": 409, "grant_changed": 409, "busy": 409}.get(exc.code, 503)
            return web.json_response(
                {"error": exc.code if status != 503 else "connectors_unavailable"}, status=status, headers=no_store,
            )

    scope = prefix + r"/{catalog:[a-z0-9][a-z0-9_-]{0,127}}"
    app.router.add_get(prefix, handle, name="connector-account-list", allow_head=False)
    if setup_config is not None:
        app.router.add_get(scope + "/resource-input", handle, name="connector-account-resource-input", allow_head=False)
    app.router.add_post(scope + "/begin", handle, name="connector-account-begin")
    app.router.add_post(scope + "/poll", handle, name="connector-account-poll")
    app.router.add_delete(scope, handle, name="connector-account-disconnect")
