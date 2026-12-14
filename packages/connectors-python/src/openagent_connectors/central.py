"""Installation-authenticated client for the signed central connector registry."""
from __future__ import annotations

import asyncio
from base64 import urlsafe_b64encode
from collections.abc import Mapping, Sequence
from copy import deepcopy
from dataclasses import dataclass
from datetime import datetime, timezone
from hashlib import sha256
import json
from pathlib import Path
from secrets import token_bytes, token_urlsafe
from time import monotonic, time
from typing import Any, Literal, NotRequired, TypedDict, cast

from .runner import ConnectorError, ConnectorRunner


class RecipientWire(TypedDict):
    workspace_id: str
    subject_id: str


@dataclass(frozen=True, slots=True)
class CentralRecipient:
    """Application-verified owner and workspace. Do not construct from tool inputs."""

    workspace_id: str
    subject_id: str

    def to_wire(self) -> RecipientWire:
        return {"workspace_id": self.workspace_id, "subject_id": self.subject_id}


class CentralOperation(TypedDict):
    name: str
    description: str
    capability: str
    provider: str
    risk: Literal["read", "draft", "write", "publish", "spend", "destructive"]
    mode: Literal["typed"]
    inputSchema: dict[str, Any]
    required_scopes: list[str]
    retry: dict[str, Any]
    preview: dict[str, Any]


class CentralCatalogItem(TypedDict):
    id: str
    name: str
    description: str
    category: str
    icon: str
    auth: Literal["none", "oauth", "token", "credentials", "custom_mcp"]
    capability: str
    provider: str
    readTools: list[str]
    agentTools: list[str]
    available: bool
    unavailableReason: NotRequired[str]
    logoSvg: NotRequired[str]
    setupUrl: NotRequired[str]
    setupInstructions: NotRequired[str]


class CentralSetup(TypedDict):
    mode: str
    credential_custody: Literal["service"]
    execution: Literal["service"]
    interaction: NotRequired[Literal["none", "hosted"]]


class CentralDescriptor(TypedDict):
    item: CentralCatalogItem
    contract_sha256: str
    operations: list[CentralOperation]
    setup: CentralSetup


class CentralResourceInput(TypedDict):
    """One non-secret string selected by an authenticated enrollment host."""

    key: str
    label: str
    description: NotRequired[str]
    max_length: int


class CentralCatalog(TypedDict):
    protocol: Literal["openagent-connectors-central/v1"]
    revision: int
    issued_at: str
    expires_at: str
    connectors: list[CentralDescriptor]


class CentralConnection(TypedDict):
    protocol: Literal["openagent-connectors-central/v1"]
    id: str
    catalog_id: str
    contract_sha256: str
    recipient: RecipientWire
    operations: list[str]
    grant_revision: int
    status: Literal["pending", "connected", "disconnected", "failed", "revoked"]
    authorization_url: NotRequired[str]
    qualification_id: NotRequired[str]


class CentralCancelCreateResult(TypedDict):
    canceled: Literal[True]
    connection_id: NotRequired[str]


def new_create_attempt_id() -> str:
    """Generate an opaque enrollment attempt ID to persist before Create."""
    return token_urlsafe(32)


def new_timed_create_attempt_id() -> str:
    """Opt into bounded Create with long-lived CancelCreate reconciliation."""
    issued = int(time())
    if not 0 < issued <= 253402297199:
        raise ConnectorError("connection_attempt_expired")
    raw = issued.to_bytes(8, "big") + token_bytes(32)
    return "t1." + urlsafe_b64encode(raw).rstrip(b"=").decode("ascii")


class CentralElicitationOption(TypedDict):
    id: str
    label: str
    allows: bool


class CentralElicitationForm(TypedDict):
    id: str
    message: str
    question: str
    options: list[CentralElicitationOption]
    expires_at: str


class CentralElicitationDecision(TypedDict):
    action: Literal["accept", "decline", "cancel"]
    option_id: NotRequired[str]


class CentralInvocation(TypedDict):
    invocation_id: str
    status: Literal["pending", "running", "succeeded", "failed", "outcome_unknown"]
    result_available: bool
    result: NotRequired[dict[str, Any]]
    elicitation: NotRequired[CentralElicitationForm]


class CentralDisconnectResult(TypedDict):
    connection: CentralConnection
    provider_revocation: Literal["confirmed", "failed", "unsupported", "unavailable"]


def reconcile_connection(previous: CentralConnection, current: CentralConnection) -> CentralConnection:
    """Reject a status update that changes a host's stored authorization binding."""
    binding = ("protocol", "id", "catalog_id", "contract_sha256", "recipient", "qualification_id")
    if (any(previous.get(key) != current.get(key) for key in binding)
            or not set(current["operations"]).issubset(previous["operations"])
            or current["grant_revision"] < previous["grant_revision"]
            or (previous["status"] in {"revoked", "disconnected"}
                and current["status"] in {"pending", "connected"})):
        raise ConnectorError("grant_changed")
    return current


def admitted_operations(catalog: CentralCatalog, connection: CentralConnection) -> tuple[CentralOperation, ...]:
    """Intersect an active, exact grant with its current verified descriptor."""
    if (connection["protocol"] != catalog["protocol"] or connection["status"] != "connected"
            or connection["grant_revision"] <= 0 or connection.get("qualification_id")):
        return ()
    for descriptor in catalog["connectors"]:
        item = descriptor["item"]
        if (item["id"] == connection["catalog_id"] and item["available"]
                and descriptor["contract_sha256"] == connection["contract_sha256"]):
            allowed = set(connection["operations"])
            return tuple(operation for operation in descriptor["operations"] if operation["name"] in allowed)
    return ()


class CentralConnectorClient:
    """Uses the version-matched runner for TLS, signatures and typed wire validation."""

    def __init__(self, executable: str | Path, *, identity_file: str | Path,
                 product: str, name: str, origin: str, trust_keys_file: str | Path):
        self._runner = ConnectorRunner(
            executable, identity_file=identity_file, product=product, name=name,
            central_origin=origin, central_trust_keys=trust_keys_file,
        )
        self._catalog_lock = asyncio.Lock()
        self._catalog: CentralCatalog | None = None
        self._catalog_digest: bytes | None = None
        self._catalog_refresh = 0.0
        self._catalog_expires: datetime | None = None

    async def close(self) -> None:
        await self._runner.close()

    async def register(self) -> str:
        registration = await self._runner.call("central.register")
        return registration["installation"]

    async def catalog(self, *, fresh: bool = False) -> CentralCatalog:
        """Return a verified snapshot with a short cache and per-client rollback defense."""
        async with self._catalog_lock:
            if (not fresh and self._catalog is not None and self._catalog_expires is not None
                    and monotonic() < self._catalog_refresh and datetime.now(timezone.utc) < self._catalog_expires):
                return deepcopy(self._catalog)
            self._catalog_refresh = 0.0
            current = cast(CentralCatalog, await self._runner.call("central.catalog"))
            content = json.dumps(current["connectors"], separators=(",", ":"), sort_keys=True)
            digest = sha256(content.encode()).digest()
            previous = self._catalog
            if previous is not None and (
                    current["revision"] < previous["revision"] or
                    (current["revision"] == previous["revision"] and digest != self._catalog_digest)):
                raise ConnectorError("central_catalog_rollback")
            expires = datetime.fromisoformat(current["expires_at"].replace("Z", "+00:00"))
            lifetime = (expires - datetime.now(timezone.utc)).total_seconds()
            if lifetime <= 0:
                raise ConnectorError("central_catalog_invalid")
            self._catalog = current
            self._catalog_digest = digest
            self._catalog_expires = expires
            self._catalog_refresh = monotonic() + min(20.0, lifetime)
            return deepcopy(current)

    async def resource_input(self, recipient: CentralRecipient, *, catalog_id: str,
                             contract_sha256: str) -> CentralResourceInput | None:
        """Return recipient-bound setup metadata verified by the native runner."""
        try:
            result = await self._runner.call("central.resource_input", {
                "catalog_id": catalog_id, "contract_sha256": contract_sha256, "recipient": recipient.to_wire(),
            })
        except ConnectorError as exc:
            if exc.code == "not_found":
                return None
            raise
        return cast(CentralResourceInput, result)

    async def create(self, recipient: CentralRecipient, *, catalog_id: str, contract_sha256: str,
                     operations: Sequence[str], config: Mapping[str, Any] | None = None,
                     attempt_id: str | None = None) -> CentralConnection:
        """Start a new connection for an explicitly approved operation set."""
        catalog = await self.catalog(fresh=True)
        descriptor = next((item for item in catalog["connectors"] if item["item"]["id"] == catalog_id), None)
        names = tuple(operations)
        if (descriptor is None or not descriptor["item"]["available"] or not names or len(set(names)) != len(names)
                or descriptor["contract_sha256"] != contract_sha256
                or not set(names).issubset(operation["name"] for operation in descriptor["operations"])):
            raise ConnectorError("connection_not_admitted")
        params: dict[str, Any] = {
            "catalog_id": catalog_id, "contract_sha256": contract_sha256,
            "recipient": recipient.to_wire(), "operations": names,
        }
        if config is not None:
            params["config"] = dict(config)
        if attempt_id is not None:
            params["attempt_id"] = attempt_id
        return cast(CentralConnection, await self._runner.call("central.create", params))

    async def cancel_create(self, recipient: CentralRecipient, *, catalog_id: str, contract_sha256: str,
                            attempt_id: str) -> CentralCancelCreateResult:
        """Close one exact attempt without fetching the current catalog or its setup config."""
        payload = {
            "recipient": recipient.to_wire(), "catalog_id": catalog_id,
            "contract_sha256": contract_sha256, "attempt_id": attempt_id,
        }
        return cast(CentralCancelCreateResult, await self._runner.call("central.cancel_create", payload))

    async def _connection_action(self, action: str, recipient: CentralRecipient,
                                 connection_id: str) -> CentralConnection:
        payload = {"recipient": recipient.to_wire(), "connection_id": connection_id}
        return cast(CentralConnection, await self._runner.call(f"central.{action}", payload))

    async def status(self, recipient: CentralRecipient, connection_id: str) -> CentralConnection:
        """Poll a grant. The broker completes a ready hosted authorization while polling."""
        return await self._connection_action("status", recipient, connection_id)

    async def complete(self, recipient: CentralRecipient, connection_id: str) -> CentralConnection:
        return await self._connection_action("complete", recipient, connection_id)

    async def refresh(self, recipient: CentralRecipient, connection_id: str) -> CentralConnection:
        return await self._connection_action("refresh", recipient, connection_id)

    async def disconnect(self, recipient: CentralRecipient, connection_id: str) -> CentralConnection:
        return await self._connection_action("disconnect", recipient, connection_id)

    async def disconnect_provider(self, recipient: CentralRecipient, connection_id: str) -> CentralDisconnectResult:
        """Explicitly request provider revocation while disconnecting the owned handle."""
        payload = {"recipient": recipient.to_wire(), "connection_id": connection_id}
        return cast(CentralDisconnectResult, await self._runner.call("central.disconnect_provider", payload))

    async def invoke(self, recipient: CentralRecipient, connection: CentralConnection, *, invocation_id: str,
                     operation: str, arguments: Mapping[str, Any], approval_id: str | None = None,
                     elicitation: Literal["form-v1"] | None = None) -> CentralInvocation:
        """Invoke an admitted operation. Only a human-facing host opts into elicitation."""
        connection = deepcopy(connection)
        if connection["recipient"] != recipient.to_wire():
            raise ConnectorError("invalid_recipient")
        provider_arguments = dict(arguments)
        if "connection_id" in provider_arguments:
            raise ConnectorError("invocation_not_admitted")
        allowed = {op["name"]: op for op in admitted_operations(await self.catalog(), connection)}
        selected = allowed.get(operation)
        if selected is None:
            raise ConnectorError("invocation_not_admitted")
        if selected["risk"] != "read" and not approval_id:
            raise ConnectorError("approval_required")
        if elicitation is not None and (elicitation != "form-v1" or selected["risk"] != "read" or approval_id is not None):
            raise ConnectorError("invocation_not_admitted")
        if "connection_id" in selected["inputSchema"].get("required", ()):
            provider_arguments["connection_id"] = connection["id"]
        request: dict[str, Any] = {
            "recipient": recipient.to_wire(), "contract_sha256": connection["contract_sha256"],
            "grant_revision": connection["grant_revision"], "invocation_id": invocation_id,
            "operation": operation, "arguments": provider_arguments,
        }
        if approval_id is not None:
            request["approval_id"] = approval_id
        if elicitation is not None:
            request["elicitation"] = elicitation
        payload = {"connection_id": connection["id"], "request": request}
        return cast(CentralInvocation, await self._runner.call("central.invoke", payload))

    async def invocation(self, recipient: CentralRecipient, connection_id: str,
                         invocation_id: str) -> CentralInvocation:
        """Read outcome metadata for the same durable ID after an uncertain response."""
        payload = {"recipient": recipient.to_wire(), "connection_id": connection_id, "invocation_id": invocation_id}
        return cast(CentralInvocation, await self._runner.call("central.invocation", payload))

    async def interactive_invocation(self, recipient: CentralRecipient, connection_id: str,
                                     invocation_id: str) -> CentralInvocation:
        """Read an opted-in invocation and its active form without invoking the provider."""
        payload = {"recipient": recipient.to_wire(), "connection_id": connection_id, "invocation_id": invocation_id}
        return cast(CentralInvocation, await self._runner.call("central.interactive_invocation", payload))

    async def decide_elicitation(self, recipient: CentralRecipient, connection: CentralConnection, *,
                                 invocation_id: str, elicitation_id: str,
                                 decision: CentralElicitationDecision) -> CentralInvocation:
        """Submit only an explicit choice from the authenticated recipient's session."""
        if connection["recipient"] != recipient.to_wire() or connection["status"] != "connected":
            raise ConnectorError("invocation_not_admitted")
        payload = {
            "connection_id": connection["id"], "invocation_id": invocation_id,
            "request": {
                "recipient": recipient.to_wire(), "contract_sha256": connection["contract_sha256"],
                "grant_revision": connection["grant_revision"], "elicitation_id": elicitation_id,
                "decision": dict(decision),
            },
        }
        return cast(CentralInvocation, await self._runner.call("central.decide_elicitation", payload))
