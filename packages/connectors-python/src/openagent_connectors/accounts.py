"""Host-owned personal account bindings for the central connector registry."""
from __future__ import annotations

from collections.abc import Callable, Mapping, Sequence
from contextlib import AbstractAsyncContextManager, suppress
from copy import deepcopy
from typing import Any, NotRequired, Protocol, TypedDict

from .central import (
    CentralConnection, CentralConnectorClient, CentralRecipient, CentralResourceInput, reconcile_connection,
)
from .runner import ConnectorError


class AccountBinding(Protocol):
    """One account in the host's serialized scope."""

    async def load(self) -> CentralConnection | None: ...
    async def save(self, connection: CentralConnection) -> None: ...
    async def delete(self) -> None: ...


class AccountStore(Protocol):
    """The host supplies durable storage under its own authenticated owner."""

    async def connections(self, owner: str) -> Sequence[CentralConnection]: ...

    def account(self, owner: str, catalog_id: str) -> AbstractAsyncContextManager[AccountBinding]: ...


class AccountStatus(TypedDict):
    catalogId: str
    status: str
    authorizationUrl: NotRequired[str]


def _status(connection: CentralConnection, *, include_url: bool = False) -> AccountStatus:
    result: AccountStatus = {"catalogId": connection["catalog_id"], "status": connection["status"]}
    if include_url and connection["status"] == "pending" and connection.get("authorization_url"):
        result["authorizationUrl"] = connection["authorization_url"]
    return result


class CentralAccountManager:
    """Lifecycle for a host-authorized, read-only account per owner and connector."""

    def __init__(self, client: CentralConnectorClient, store: AccountStore,
                 recipient: Callable[[str], CentralRecipient]):
        self.client = client
        self._store = store
        self._recipient = recipient

    def recipient(self, owner: str) -> CentralRecipient:
        return self._recipient(owner)

    async def connections(self, owner: str) -> tuple[CentralConnection, ...]:
        recipient = self.recipient(owner).to_wire()
        return tuple(row for row in await self._store.connections(owner) if row["recipient"] == recipient)

    async def list(self, owner: str) -> list[AccountStatus]:
        return [_status(row) for row in await self.connections(owner)]

    async def resource_input(self, owner: str, catalog_id: str) -> CentralResourceInput | None:
        """Return setup metadata for the authenticated owner's selected connector."""
        recipient = self.recipient(owner)
        descriptor = next(
            (row for row in (await self.client.catalog(fresh=True))["connectors"]
             if row["item"]["id"] == catalog_id and row["item"]["available"]),
            None,
        )
        if descriptor is None:
            raise ConnectorError("connection_not_admitted")
        if descriptor["item"]["auth"] != "oauth":
            return None
        await self.client.register()
        return await self.client.resource_input(
            recipient, catalog_id=catalog_id, contract_sha256=descriptor["contract_sha256"],
        )

    async def begin(self, owner: str, catalog_id: str, *, config: Mapping[str, Any] | None = None) -> AccountStatus:
        """Enroll using configuration approved by the authenticated host for this owner.

        Configuration applies only to a new connection. Pending and active
        connections keep their original resource selection.
        """
        recipient = self.recipient(owner)
        selection = deepcopy(dict(config)) if config is not None else None
        created: CentralConnection | None = None
        try:
            async with self._store.account(owner, catalog_id) as account:
                current = await self._load(account, recipient, catalog_id)
                if current is not None and current["status"] == "connected":
                    return _status(current)
                if current is not None and current["status"] == "pending":
                    try:
                        updated = reconcile_connection(current, await self.client.status(recipient, current["id"]))
                    except ConnectorError as exc:
                        if exc.code == "authorization_not_ready":
                            return _status(current, include_url=True)
                        if exc.code != "authorization_expired":
                            raise
                    else:
                        if updated["status"] in {"pending", "connected"}:
                            if updated != current:
                                await account.save(updated)
                            return _status(updated, include_url=True)
                    await self._disconnect(account, recipient, current)
                descriptor = next(
                    (row for row in (await self.client.catalog(fresh=True))["connectors"]
                     if row["item"]["id"] == catalog_id and row["item"]["available"]),
                    None,
                )
                if descriptor is None:
                    raise ConnectorError("connection_not_admitted")
                readable = set(descriptor["item"]["readTools"])
                operations = [operation["name"] for operation in descriptor["operations"]
                              if operation["risk"] == "read" and operation["name"] in readable]
                if not operations:
                    raise ConnectorError("connection_not_admitted")
                await self.client.register()
                created = await self.client.create(
                    recipient, catalog_id=catalog_id, contract_sha256=descriptor["contract_sha256"], operations=operations,
                    config=selection,
                )
                await account.save(created)
                return _status(created, include_url=True)
        except Exception:
            if created is not None:
                # A failed commit acknowledgement can hide a successful write.
                # Read the exact binding again before compensating remotely.
                with suppress(Exception):
                    async with self._store.account(owner, catalog_id) as recovery:
                        persisted = await self._load(recovery, recipient, catalog_id)
                        if persisted is None or persisted["id"] != created["id"]:
                            await self.client.disconnect(recipient, created["id"])
            raise

    async def poll(self, owner: str, catalog_id: str) -> AccountStatus:
        recipient = self.recipient(owner)
        async with self._store.account(owner, catalog_id) as account:
            current = await self._load(account, recipient, catalog_id)
            if current is None:
                raise ConnectorError("connection_not_found")
            updated = reconcile_connection(current, await self.client.status(recipient, current["id"]))
            if updated != current:
                await account.save(updated)
            return _status(updated)

    async def disconnect(self, owner: str, catalog_id: str) -> None:
        recipient = self.recipient(owner)
        async with self._store.account(owner, catalog_id) as account:
            current = await self._load(account, recipient, catalog_id)
            if current is not None:
                await self._disconnect(account, recipient, current)

    async def _disconnect(self, account: AccountBinding, recipient: CentralRecipient,
                          current: CentralConnection) -> None:
        try:
            updated = reconcile_connection(current, await self.client.disconnect(recipient, current["id"]))
            if updated["status"] != "disconnected":
                raise ConnectorError("connection_not_ready")
        except ConnectorError as exc:
            if exc.code != "connection_not_found":
                raise
        await account.delete()

    async def disconnect_all(self, owner: str) -> None:
        for current in await self.connections(owner):
            await self.disconnect(owner, current["catalog_id"])

    @staticmethod
    async def _load(account: AccountBinding, recipient: CentralRecipient, catalog_id: str) -> CentralConnection | None:
        current = await account.load()
        if current is not None and (current["recipient"] != recipient.to_wire() or current["catalog_id"] != catalog_id):
            raise ConnectorError("invalid_recipient")
        return current
