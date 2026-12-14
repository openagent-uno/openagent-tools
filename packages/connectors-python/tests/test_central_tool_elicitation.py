import asyncio
from dataclasses import asdict
from datetime import datetime, timedelta, timezone
from types import SimpleNamespace
import unittest
from unittest.mock import AsyncMock

from openagent_connectors import (
    CentralConnectorClient, CentralReadToolSource, CentralRecipient, CentralToolConnection,
    CentralToolDecisionPrompt, CentralToolScope, ConnectorError,
)
from openagent_tool_protocol import ToolResult


_OPERATION = "files.google_sheets_mcp.values.get"
_CONTEXT = object()
_ARGUMENTS = {"spreadsheet_id": "fixture", "range": "A1"}
_FORM_ID = "keep-form-id-private"
_MESSAGE = "Private fixture approval display"


def choice(action="accept", index=0):
    return SimpleNamespace(action=action, option_index=index)


class CentralToolElicitationTest(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.recipient = CentralRecipient("workspace", "owner")
        self.connection = {
            "protocol": "openagent-connectors-central/v1",
            "id": "private-connection",
            "catalog_id": "google-sheets-mcp",
            "contract_sha256": "a" * 64,
            "recipient": self.recipient.to_wire(),
            "operations": [_OPERATION],
            "grant_revision": 9,
            "status": "connected",
        }
        self.form = {
            "id": _FORM_ID,
            "message": _MESSAGE,
            "question": "Read the requested range?",
            "options": [
                {"id": "allow-once", "label": "Allow the read once", "allows": True},
                {"id": "deny-once", "label": "Do not allow", "allows": False},
            ],
            "expires_at": (datetime.now(timezone.utc) + timedelta(seconds=60)).isoformat(),
        }
        self.operation = {
            "name": _OPERATION, "risk": "read", "provider": "google_sheets_mcp", "description": "Read a range.",
            "inputSchema": {"type": "object", "required": list(_ARGUMENTS), "additionalProperties": False,
                            "properties": {name: {"type": "string"} for name in _ARGUMENTS}},
        }
        self.client = AsyncMock(spec=CentralConnectorClient)
        self.client.catalog.return_value = {"protocol": self.connection["protocol"], "connectors": [{
            "item": {"id": "google-sheets-mcp", "available": True},
            "contract_sha256": self.connection["contract_sha256"], "operations": [self.operation],
        }]}
        self.client.invoke.side_effect = self.pending
        self.client.decide_elicitation.side_effect = self.succeed
        self.resolve = AsyncMock(return_value=CentralToolScope(self.recipient, (CentralToolConnection(self.connection),)))
        self.callback = AsyncMock(return_value=choice())
        self.source = self.tool_source(self.callback)
        ((self.name, self.discovered_schema),) = await self.source.discover(_CONTEXT)

    def tool_source(self, callback=None, operations=(_OPERATION,)):
        return CentralReadToolSource(
            self.client, resolve=self.resolve, definition_factory=lambda name, description, schema: (name, schema),
            request_decision=callback, interactive_operations=operations,
        )

    async def pending(self, recipient, connection, *, invocation_id, **kwargs):
        return {"invocation_id": invocation_id, "status": "pending", "result_available": False, "elicitation": self.form}

    async def succeed(self, recipient, connection, *, invocation_id, **kwargs):
        return {"invocation_id": invocation_id, "status": "succeeded", "result_available": True,
                "result": {"data": {"values": [["reading"]]}}}

    def assert_private_failure(self, result, expected):
        error = ToolResult.from_wire(result)
        self.assertTrue(error.is_error)
        self.assertEqual(error.structured_content["error"], expected)
        for value in (_FORM_ID, _MESSAGE, self.form["options"][0]["label"], self.connection["id"], "allow-once"):
            self.assertNotIn(value, str(result))

    async def test_default_and_unlisted_operations_remain_in_self_mode(self):
        self.client.invoke.side_effect = self.succeed
        for source in (
            self.tool_source(operations=()),
            self.tool_source(self.callback, operations=("files.google_calendar_mcp.events.list",)),
        ):
            self.assertEqual(await source.call_tool(self.name, _ARGUMENTS, _CONTEXT), {"values": [["reading"]]})
            self.assertNotIn("elicitation", self.client.invoke.await_args.kwargs)
        self.callback.assert_not_awaited()
        self.client.decide_elicitation.assert_not_awaited()
        denied = await self.source.call_tool(self.name, {**_ARGUMENTS, "elicitation": "form-v1"}, _CONTEXT)
        self.assert_private_failure(denied, "invalid_arguments")
        self.assertNotIn("elicitation", self.discovered_schema["properties"])
        with self.assertRaises(ValueError):
            self.tool_source(self.callback, operations=("other.operation",))
        with self.assertRaises(ValueError):
            self.tool_source()

    async def test_private_qualification_does_not_broaden_discovery(self):
        self.connection["qualification_id"] = "private-qualification"
        self.assertEqual(await self.source.discover(_CONTEXT), ())
        result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(result, "invocation_not_admitted")
        self.client.invoke.assert_not_awaited()

    async def test_allows_once_with_same_task_scope_form_and_invocation(self):
        same_task = asyncio.current_task()

        async def decide(context, prompt):
            self.assertIs(context, _CONTEXT)
            self.assertIs(asyncio.current_task(), same_task)
            self.assertIsInstance(prompt, CentralToolDecisionPrompt)
            self.assertEqual(prompt.message, _MESSAGE)
            self.assertEqual(set(asdict(prompt)), {"message", "question", "options", "expires_at"})
            self.assertEqual(asdict(prompt)["options"][0], {"label": "Allow the read once", "allows": True})
            self.assertNotIn(_FORM_ID, str(prompt))
            self.client.decide_elicitation.assert_not_awaited()
            return choice()

        self.callback.side_effect = decide
        result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assertEqual(result, {"values": [["reading"]]})
        self.client.invoke.assert_awaited_once()
        started = self.client.invoke.await_args
        self.assertEqual(started.kwargs["elicitation"], "form-v1")
        self.assertEqual(started.kwargs["arguments"], _ARGUMENTS)
        self.client.decide_elicitation.assert_awaited_once_with(
            self.recipient, self.connection, invocation_id=started.kwargs["invocation_id"],
            elicitation_id=_FORM_ID, decision={"action": "accept", "option_id": "allow-once"},
        )
        self.assertEqual(sum(call.kwargs == {"fresh": True} for call in self.client.catalog.await_args_list), 2)

    async def test_delivers_decline_and_explicit_cancel_without_result(self):
        for action in ("decline", "cancel"):
            with self.subTest(action=action):
                self.callback.return_value = choice(action, None)
                result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
                self.assert_private_failure(result, "connector_result_unavailable")
                # Even a successful fixture response after denial may not publish data.
                self.assertNotIn("reading", str(result))
                self.assertEqual(self.client.decide_elicitation.await_args.kwargs["decision"], {"action": action})
        self.assertEqual(self.client.decide_elicitation.await_count, 2)
        ids = [call.kwargs["invocation_id"] for call in self.client.decide_elicitation.await_args_list]
        self.assertEqual(len(set(ids)), 2)

    async def test_invalid_or_foreign_response_never_submits(self):
        for response in (
            choice("accept", 1), choice("accept", True), choice("accept", 20), choice("decline", 0),
            SimpleNamespace(request_id="another-request", respondent="other", decision=choice()),
        ):
            with self.subTest(response=response):
                self.callback.return_value = response
                result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
                self.assert_private_failure(result, "connector_decision_unavailable")
        self.client.decide_elicitation.assert_not_awaited()

    async def test_foreign_invocation_and_non_one_time_form_never_display(self):
        for invalid in ("foreign_id", "persistent"):
            with self.subTest(invalid=invalid):
                async def run(recipient, connection, *, invocation_id, **kwargs):
                    outcome = await self.pending(recipient, connection, invocation_id=invocation_id)
                    if invalid == "foreign_id":
                        outcome["invocation_id"] = "another-invocation"
                    else:
                        outcome["elicitation"] = {**self.form, "options": [
                            {"id": "always", "label": "Always allow", "allows": True},
                            self.form["options"][1],
                        ]}
                    return outcome

                self.client.invoke.side_effect = run
                result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
                self.assert_private_failure(result, "connector_decision_unavailable")
        self.callback.assert_not_awaited()
        self.client.decide_elicitation.assert_not_awaited()

    async def test_revoked_revised_or_unpublished_grant_never_resumes(self):
        initial = self.resolve.return_value
        for change in ("revoked", "revision", "recipient", "operation", "unpublished"):
            with self.subTest(change=change):
                async def decide(context, prompt):
                    if change == "revoked":
                        self.resolve.return_value = None
                    elif change == "revision":
                        self.connection["grant_revision"] += 1
                    elif change == "recipient":
                        recipient = CentralRecipient("workspace", "stranger")
                        self.connection["recipient"] = recipient.to_wire()
                        self.resolve.return_value = CentralToolScope(recipient, initial.connections)
                    elif change == "operation":
                        self.operation["risk"] = "write"
                    else:
                        self.client.catalog.return_value["connectors"][0]["item"]["available"] = False
                    return choice()

                self.callback.side_effect = decide
                result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
                self.assert_private_failure(result, "invocation_not_admitted")
                self.connection["grant_revision"] = 9
                self.connection["recipient"] = self.recipient.to_wire()
                self.operation["risk"] = "read"
                self.client.catalog.return_value["connectors"][0]["item"]["available"] = True
                self.resolve.return_value = initial
        self.assertEqual(self.callback.await_count, 5)
        self.client.decide_elicitation.assert_not_awaited()

    async def test_expired_and_timed_out_forms_never_submit(self):
        self.form["expires_at"] = (datetime.now(timezone.utc) - timedelta(seconds=1)).isoformat()
        expired = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(expired, "connector_decision_unavailable")
        self.callback.assert_not_awaited()
        self.form["expires_at"] = (datetime.now(timezone.utc) + timedelta(milliseconds=250)).isoformat()
        withdrawn = asyncio.Event()

        async def decide(context, prompt):
            try:
                await asyncio.Future()
            finally:
                withdrawn.set()

        self.callback.side_effect = decide
        timed_out = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(timed_out, "connector_decision_unavailable")
        self.assertTrue(withdrawn.is_set())
        self.client.decide_elicitation.assert_not_awaited()

    async def test_cancelled_task_does_not_resume_if_callback_swallows_cancellation(self):
        prompted = asyncio.Event()

        async def decide(context, prompt):
            prompted.set()
            try:
                await asyncio.Future()
            except asyncio.CancelledError:
                return choice()

        self.callback.side_effect = decide
        run = asyncio.create_task(self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT))
        await asyncio.wait_for(prompted.wait(), 2)
        run.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await run
        self.client.decide_elicitation.assert_not_awaited()

    async def test_failing_host_and_uncertain_submission_are_never_replayed(self):
        self.callback.side_effect = PermissionError(_MESSAGE)
        unavailable = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(unavailable, "connector_decision_unavailable")
        self.client.decide_elicitation.assert_not_awaited()

        self.callback.side_effect = None
        self.client.decide_elicitation.side_effect = ConnectorError("central_transport_unavailable")
        failed = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(failed, "central_transport_unavailable")
        self.client.decide_elicitation.assert_awaited_once()
        self.client.interactive_invocation.assert_not_awaited()
        self.assertEqual(self.client.invoke.await_count, 2)

    async def test_no_second_form_is_exposed_or_submitted(self):
        self.client.decide_elicitation.side_effect = self.pending
        result = await self.source.call_tool(self.name, _ARGUMENTS, _CONTEXT)
        self.assert_private_failure(result, "connector_decision_unavailable")
        self.callback.assert_awaited_once()
        self.client.decide_elicitation.assert_awaited_once()
