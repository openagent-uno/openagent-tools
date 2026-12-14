"""Read-only capability source for host-authorized central connector grants."""
from __future__ import annotations

import asyncio
from collections.abc import Awaitable, Callable, Collection, Mapping, Sequence
from copy import deepcopy
from dataclasses import dataclass
from datetime import datetime, timezone
from hashlib import sha256
import json
import re
from typing import Any, Generic, Literal, Protocol, TypeVar
from uuid import uuid4

from openagent_tool_protocol import ToolResult

from .central import (
    CentralConnection, CentralConnectorClient, CentralElicitationDecision, CentralElicitationForm,
    CentralInvocation, CentralOperation, CentralRecipient, admitted_operations,
)
from ._result_attribution import attach_credit, credit_source, reauthorize_credit, take_credit
from .runner import ConnectorError

Context = TypeVar("Context")
Definition = TypeVar("Definition")

_INTERACTIVE_WORKSPACE_OPERATIONS = {
    "files.google_sheets_mcp.values.get": ("google-sheets-mcp", "google_sheets_mcp"),
    "files.google_tasks_mcp.task_lists.list": ("google-tasks-mcp", "google_tasks_mcp"),
    "files.google_tasks_mcp.tasks.list": ("google-tasks-mcp", "google_tasks_mcp"),
    "files.google_calendar_mcp.calendars.list": ("google-calendar-mcp", "google_calendar_mcp"),
    "files.google_calendar_mcp.events.list": ("google-calendar-mcp", "google_calendar_mcp"),
}
_WORKSPACE_ONE_TIME_OPTIONS = {"allow-once": True, "deny-once": False}
_INVOCATION_STATUSES = frozenset(("pending", "running", "succeeded", "failed", "outcome_unknown"))
_GRANT_BINDING_FIELDS = ("id", "catalog_id", "contract_sha256", "grant_revision", "recipient")


@dataclass(frozen=True, slots=True)
class CentralToolConnection:
    connection: CentralConnection
    label: str = ""


@dataclass(frozen=True, slots=True)
class CentralToolScope:
    recipient: CentralRecipient
    connections: Sequence[CentralToolConnection]


@dataclass(frozen=True, slots=True)
class CentralToolDecisionOption:
    label: str
    allows: bool


@dataclass(frozen=True, slots=True)
class CentralToolDecisionPrompt:
    message: str
    question: str
    options: tuple[CentralToolDecisionOption, ...]
    expires_at: datetime


class CentralToolDecision(Protocol):
    @property
    def action(self) -> Literal["accept", "decline", "cancel"]: ...

    @property
    def option_index(self) -> int | None: ...


class _DecisionUnavailable(PermissionError):
    pass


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


def _read_error(code: str, *, mcp: bool, message: str | None = None, status: str | None = None) -> dict[str, Any]:
    details = {"error": code}
    if status is not None:
        details["status"] = status
    if not mcp:
        return details
    return {**ToolResult.text(message or code, structured=details, is_error=True).to_wire(), **details}


def _workspace_prompt(form: CentralElicitationForm) -> tuple[CentralToolDecisionPrompt, tuple[str, ...]]:
    options = tuple(form["options"])
    option_ids = tuple(item["id"] for item in options)
    if len(option_ids) != len(_WORKSPACE_ONE_TIME_OPTIONS) or set(option_ids) != _WORKSPACE_ONE_TIME_OPTIONS.keys():
        raise _DecisionUnavailable
    if any(item["allows"] is not _WORKSPACE_ONE_TIME_OPTIONS[item["id"]] for item in options):
        raise _DecisionUnavailable
    expiry = datetime.fromisoformat(form["expires_at"])
    if expiry.utcoffset() is None:
        raise _DecisionUnavailable
    if not _is_display_text(form["message"], 4096) or not _is_display_text(form["question"], 512):
        raise _DecisionUnavailable
    if any(not _is_display_text(item["label"], 256) for item in options) or len({item["label"] for item in options}) != len(options):
        raise _DecisionUnavailable
    prompt = CentralToolDecisionPrompt(
        form["message"], form["question"],
        tuple(CentralToolDecisionOption(item["label"], item["allows"]) for item in options),
        expiry,
    )
    return prompt, option_ids


def _is_display_text(value: object, limit: int) -> bool:
    return isinstance(value, str) and bool(value.strip()) and len(value.encode("utf-8")) <= limit


def _workspace_decision(choice: CentralToolDecision, prompt: CentralToolDecisionPrompt,
                        option_ids: tuple[str, ...]) -> CentralElicitationDecision:
    action, index = choice.action, choice.option_index
    if action == "accept":
        if type(index) is int and 0 <= index < len(option_ids) and prompt.options[index].allows:
            return {"action": "accept", "option_id": option_ids[index]}
    elif index is None:
        if action == "decline":
            return {"action": "decline"}
        if action == "cancel":
            return {"action": "cancel"}
    raise _DecisionUnavailable


def _check_active_task() -> None:
    task = asyncio.current_task()
    if task is not None and task.cancelling():
        raise asyncio.CancelledError


def _time_until_expiry(prompt: CentralToolDecisionPrompt) -> float:
    _check_active_task()
    remaining = (prompt.expires_at - datetime.now(timezone.utc)).total_seconds()
    if remaining <= 0:
        raise _DecisionUnavailable
    return remaining


class CentralReadToolSource(Generic[Context, Definition]):
    """Discover and execute the current principal's read grants through Core's public seam.

    The host resolves current owner, consent, audience and any session constraints
    on every call. It supplies its ToolDefinition factory through the public interface.
    """

    def __init__(self, client: CentralConnectorClient, *,
                 resolve: Callable[[Context], Awaitable[CentralToolScope | None]],
                 definition_factory: Callable[[str, str, Mapping[str, Any]], Definition],
                 request_decision: Callable[[Context, CentralToolDecisionPrompt], Awaitable[CentralToolDecision]] | None = None,
                 interactive_operations: Collection[str] = ()):
        enabled = frozenset(interactive_operations)
        if enabled and (request_decision is None or not enabled <= _INTERACTIVE_WORKSPACE_OPERATIONS.keys()):
            raise ValueError("Interactive Workspace operations require an authenticated decision callback and a supported operation")
        self._client = client
        self._resolve = resolve
        self._definition_factory = definition_factory
        self._request_decision = request_decision
        self._interactive_operations = enabled
        self._result_credit_owner = object()

    async def _bindings(self, context: Context, *, fresh: bool = False) -> dict[str, _BoundRead]:
        scope = await self._resolve(context)
        if scope is None or not scope.connections:
            return {}
        catalog = await self._client.catalog(fresh=True) if fresh else await self._client.catalog()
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

    async def _same_grant(self, name: str, original: _BoundRead, context: Context, *, fresh: bool = False) -> bool:
        current = (await self._bindings(context, fresh=fresh)).get(name)
        if current is None or current.recipient != original.recipient or current.operation != original.operation:
            return False
        connection, initial = current.grant.connection, original.grant.connection
        return all(connection[key] == initial[key] for key in _GRANT_BINDING_FIELDS)

    async def _invoke_interactive(self, name: str, bound: _BoundRead, arguments: Mapping[str, Any],
                                  context: Context) -> CentralInvocation:
        callback = self._request_decision
        if callback is None:
            raise _DecisionUnavailable
        _check_active_task()
        invocation_id = uuid4().hex
        connection = bound.grant.connection
        outcome = await self._client.invoke(
            bound.recipient, connection, invocation_id=invocation_id, operation=bound.operation["name"],
            arguments=arguments, elicitation="form-v1",
        )
        if outcome.get("invocation_id") != invocation_id or outcome.get("status") not in _INVOCATION_STATUSES:
            raise _DecisionUnavailable
        if outcome["status"] != "pending":
            if "elicitation" in outcome:
                raise _DecisionUnavailable
            return outcome
        if outcome["result_available"] or "result" in outcome:
            raise _DecisionUnavailable
        try:
            form = outcome["elicitation"]
            form_id = form["id"]
            if re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}", form_id) is None:
                raise _DecisionUnavailable
            prompt, option_ids = _workspace_prompt(form)
        except (AttributeError, KeyError, TypeError, ValueError):
            raise _DecisionUnavailable from None
        if not await self._same_grant(name, bound, context, fresh=True):
            raise PermissionError
        try:
            # Direct await preserves a host's authenticated current-task scope.
            async with asyncio.timeout(_time_until_expiry(prompt)) as timeout:
                choice = await callback(context, prompt)
            if timeout.expired():
                raise _DecisionUnavailable
            decision = _workspace_decision(choice, prompt, option_ids)
        except Exception:
            raise _DecisionUnavailable from None
        _time_until_expiry(prompt)
        if not await self._same_grant(name, bound, context, fresh=True):
            raise PermissionError
        _time_until_expiry(prompt)
        # Make one submission. Only the broker can consume the original form.
        outcome = await self._client.decide_elicitation(
            bound.recipient, connection, invocation_id=invocation_id, elicitation_id=form_id, decision=decision,
        )
        if outcome.get("invocation_id") != invocation_id or "elicitation" in outcome or outcome.get("status") not in ("succeeded", "failed"):
            raise _DecisionUnavailable
        if decision["action"] != "accept":
            return {"invocation_id": invocation_id, "status": "failed", "result_available": False}
        return outcome

    async def call_tool(self, name: str, arguments: Mapping[str, Any], context: Context, *, mcp_errors: bool = True) -> Any:
        def read_error(code: str, *, message: str | None = None, status: str | None = None) -> dict[str, Any]:
            return _read_error(code, mcp=mcp_errors, message=message, status=status)

        if "connection_id" in arguments:
            return read_error("invocation_not_admitted")
        try:
            bound = (await self._bindings(context)).get(name)
            if bound is None:
                return read_error("invocation_not_admitted")
            if not _accepts_argument_names(bound.operation["inputSchema"], arguments):
                return read_error("invalid_arguments", message="Use the property names and required fields from the tool's input schema.")
            operation = bound.operation["name"]
            source = credit_source(bound.grant.connection["catalog_id"], bound.operation) if mcp_errors else None
            if operation in self._interactive_operations:
                if _INTERACTIVE_WORKSPACE_OPERATIONS[operation] != (
                    bound.grant.connection["catalog_id"], bound.operation.get("provider"),
                ):
                    return read_error("invocation_not_admitted")
                bound = deepcopy(bound)
                outcome = await self._invoke_interactive(name, bound, arguments, context)
                if not await self._same_grant(name, bound, context):
                    return read_error("invocation_not_admitted")
            else:
                invocation_id = uuid4().hex
                if source is not None:
                    bound = deepcopy(bound)
                    arguments = deepcopy(dict(arguments))
                outcome = await self._client.invoke(
                    bound.recipient, bound.grant.connection, invocation_id=invocation_id,
                    operation=operation, arguments=arguments,
                )
                # Consent, recipient and account selection can change during a read.
                if source is not None:
                    if outcome.get("invocation_id") != invocation_id or not await self._same_grant(name, bound, context):
                        return read_error("invocation_not_admitted")
                else:
                    current = (await self._bindings(context)).get(name)
                    if current is None or current.recipient != bound.recipient:
                        return read_error("invocation_not_admitted")
        except ConnectorError as exc:
            return read_error(exc.code)
        except _DecisionUnavailable:
            return read_error("connector_decision_unavailable")
        except PermissionError:
            return read_error("invocation_not_admitted")
        if outcome["status"] != "succeeded" or not outcome["result_available"]:
            return read_error("connector_result_unavailable", status=outcome["status"])
        result = outcome["result"]
        if source is not None:
            async def still_authorized() -> bool:
                try:
                    if not await self._same_grant(name, bound, context, fresh=True):
                        return False
                    original = bound.grant.connection
                    current = await self._client.status(bound.recipient, original["id"])
                    if (current["status"] != "connected" or bound.operation["name"] not in current["operations"] or
                            any(current[key] != original[key] for key in _GRANT_BINDING_FIELDS)):
                        return False
                    return await self._same_grant(name, bound, context)
                except ConnectorError:
                    return False

            return attach_credit(source, result, self._result_credit_owner, name, arguments, context, still_authorized)
        return result.get("data")

    def verified_result_attributions(self, name: str, arguments: Mapping[str, Any], result: Any,
                                     context: Context) -> tuple[dict[str, str], ...]:
        """Return source credit for this exact read after host publication."""
        return take_credit(self._result_credit_owner, name, arguments, result, context)

    async def reauthorize_result_attributions(self, name: str, arguments: Mapping[str, Any], result: Any,
                                              context: Context) -> None:
        """Recheck the same connector grant before admitting or finalizing credit."""
        await reauthorize_credit(self._result_credit_owner, name, arguments, result, context)
