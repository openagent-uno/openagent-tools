"""Read-only capability source for host-authorized central connector grants."""
from __future__ import annotations

from collections.abc import Awaitable, Callable, Mapping, Sequence
from copy import deepcopy
from dataclasses import dataclass
from hashlib import sha256
import json
import re
from typing import Any, Generic, TypeVar
from uuid import uuid4

from openagent_tool_protocol import ToolResult

from .central import CentralConnection, CentralConnectorClient, CentralOperation, CentralRecipient, admitted_operations
from .runner import ConnectorError

Context = TypeVar("Context")
Definition = TypeVar("Definition")


@dataclass(frozen=True, slots=True)
class CentralToolConnection:
    connection: CentralConnection
    label: str = ""


@dataclass(frozen=True, slots=True)
class CentralToolScope:
    recipient: CentralRecipient
    connections: Sequence[CentralToolConnection]


@dataclass(frozen=True, slots=True)
class _BoundRead:
    recipient: CentralRecipient
    grant: CentralToolConnection
    operation: CentralOperation


def _tool_name(connection: CentralConnection, operation: str) -> str:
    # The model's name never carries the connection handle. A revoked or revised
    # grant therefore cannot fall through to another account with the same tools.
    binding = json.dumps((connection["id"], connection["contract_sha256"],
                          connection["grant_revision"], operation), separators=(",", ":"))
    suffix = sha256(binding.encode()).hexdigest()[:24]
    prefix = re.sub(r"[^A-Za-z0-9_-]", "_", operation)[:39]
    return f"{prefix}_{suffix}"


def _model_schema(signed_schema: dict[str, Any]) -> dict[str, Any]:
    schema = deepcopy(signed_schema)
    properties = schema.get("properties")
    if isinstance(properties, dict):
        properties.pop("connection_id", None)
    required = schema.get("required")
    if isinstance(required, list):
        schema["required"] = [name for name in required if name != "connection_id"]
    return schema


def _accepts_argument_names(schema: Mapping[str, Any], arguments: Mapping[str, Any]) -> bool:
    """Check explicit root fields while leaving full schema validation to Central."""
    if schema.get("type") != "object":
        return True
    required = schema.get("required", [])
    if isinstance(required, list) and any(
        isinstance(name, str) and name != "connection_id" and name not in arguments
        for name in required
    ):
        return False
    properties = schema.get("properties", {})
    if schema.get("additionalProperties") is False and not schema.get("patternProperties") and isinstance(properties, dict):
        return arguments.keys() <= properties.keys()
    return True


def _read_error(code: str, *, message: str | None = None, status: str | None = None) -> dict[str, Any]:
    details = {"error": code}
    if status is not None:
        details["status"] = status
    return {**ToolResult.text(message or code, structured=details, is_error=True).to_wire(), **details}


class CentralReadToolSource(Generic[Context, Definition]):
    """Discover and execute the current principal's read grants through Core's public seam.

    The host resolves current owner, consent, audience and any session constraints
    on every call. It supplies its ToolDefinition factory through the public interface.
    """

    def __init__(self, client: CentralConnectorClient, *,
                 resolve: Callable[[Context], Awaitable[CentralToolScope | None]],
                 definition_factory: Callable[[str, str, Mapping[str, Any]], Definition]):
        self._client = client
        self._resolve = resolve
        self._definition_factory = definition_factory

    async def _bindings(self, context: Context) -> dict[str, _BoundRead]:
        scope = await self._resolve(context)
        if scope is None or not scope.connections:
            return {}
        catalog = await self._client.catalog()
        bindings = {}
        recipient = scope.recipient.to_wire()
        for grant in scope.connections:
            connection = grant.connection
            if connection["recipient"] != recipient:
                continue
            for operation in admitted_operations(catalog, connection):
                if operation["risk"] != "read":
                    continue
                name = _tool_name(connection, operation["name"])
                if name in bindings:
                    raise ConnectorError("grant_changed")
                bindings[name] = _BoundRead(scope.recipient, grant, operation)
        return bindings

    async def discover(self, context: Context) -> tuple[Definition, ...]:
        try:
            bindings = await self._bindings(context)
        except (ConnectorError, PermissionError):
            # A closed connector feed must not take down unrelated tool sources.
            return ()
        definitions = []
        for name, bound in bindings.items():
            description = bound.operation["description"]
            if bound.grant.label:
                label = json.dumps(bound.grant.label[:128], ensure_ascii=True)
                description += f" User-provided account label {label}."
            definitions.append(self._definition_factory(name, description, _model_schema(bound.operation["inputSchema"])))
        return tuple(definitions)

    async def call_tool(self, name: str, arguments: Mapping[str, Any], context: Context) -> Any:
        if "connection_id" in arguments:
            return _read_error("invocation_not_admitted")
        try:
            bound = (await self._bindings(context)).get(name)
            if bound is None:
                return _read_error("invocation_not_admitted")
            if not _accepts_argument_names(bound.operation["inputSchema"], arguments):
                return _read_error("invalid_arguments", message="Use the property names and required fields from the tool's input schema.")
            outcome = await self._client.invoke(
                bound.recipient, bound.grant.connection, invocation_id=uuid4().hex,
                operation=bound.operation["name"], arguments=arguments,
            )
            # Consent, recipient and account selection can change during a read.
            current = (await self._bindings(context)).get(name)
            if current is None or current.recipient != bound.recipient:
                return _read_error("invocation_not_admitted")
        except ConnectorError as exc:
            return _read_error(exc.code)
        except PermissionError:
            return _read_error("invocation_not_admitted")
        if outcome["status"] != "succeeded" or not outcome["result_available"]:
            return _read_error("connector_result_unavailable", status=outcome["status"])
        return outcome["result"].get("data")
