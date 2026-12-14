from copy import copy
import json
import unittest
from unittest.mock import AsyncMock

from openagent_connectors import CentralReadToolSource, CentralRecipient, CentralToolConnection, CentralToolScope
from openagent_connectors.central import CentralConnectorClient
from openagent_tool_protocol import ToolResult


_PROTOCOL = "openagent-connectors-central/v1"
_UTC_TIME = "2026-12-14T04:37:00Z"
_SWISS = {
    "arguments": {"from_id": "8501120", "to_id": "8501008"},
    "catalog_id": "swiss-public-transport",
    "operation": "files.swiss_public_transport.connections.list",
    "data": {
        "from_id": "8501120", "to_id": "8501008", "connections": [], "fetched_at": _UTC_TIME,
        "attribution": "Timetable data: opentransportdata.swiss, via Transport API by Opendata.ch",
        "source_url": "https://opentransportdata.swiss/",
        "projection": "Selected timetable fields and UTC times by OpenAgent",
    },
    "credit": {
        "label": "Timetable data: opentransportdata.swiss, via Transport API by Opendata.ch",
        "url": "https://opentransportdata.swiss/",
        "detail": "Selected timetable fields and UTC times by OpenAgent",
    },
}
_AURORA = {
    "arguments": {"latitude": 64.5, "longitude": -18.5},
    "catalog_id": "aurora",
    "operation": "files.aurora.forecast.get_cell",
    "data": {
        "grid_longitude": 342, "grid_latitude": 65, "model_value": 8, "fetched_at": _UTC_TIME,
        "observation_time": _UTC_TIME, "forecast_time": "2026-12-14T05:43:00Z",
        "attribution": "NOAA Space Weather Prediction Center OVATION forecast",
        "source_url": "https://www.spaceweather.gov/products/aurora-30-minute-forecast",
        "projection": "OpenAgent selects a single forecast cell and preserves its published value.",
    },
    "credit": {
        "label": "NOAA Space Weather Prediction Center OVATION forecast",
        "url": "https://www.spaceweather.gov/products/aurora-30-minute-forecast",
        "detail": "OpenAgent selects a single forecast cell and preserves its published value. "
                  "Observation 2026-12-14T04:37:00Z, forecast 2026-12-14T05:43:00Z.",
    },
}


class CentralResultAttributionTest(unittest.IsolatedAsyncioTestCase):
    async def make_source(self, fixture, *, catalog_id=None, provider=None, operation=None, mode="typed"):
        self.context = object()
        self.recipient = CentralRecipient("workspace", "owner")
        self.arguments = fixture["arguments"]
        name = operation or fixture["operation"]
        self.connection = {
            "protocol": _PROTOCOL, "id": "owned-connection", "catalog_id": catalog_id or fixture["catalog_id"],
            "contract_sha256": "a" * 64, "recipient": self.recipient.to_wire(),
            "operations": [name], "grant_revision": 3, "status": "connected",
        }
        self.client = AsyncMock(spec=CentralConnectorClient)
        self.client.status.return_value = dict(self.connection)
        self.client.catalog.return_value = {"protocol": _PROTOCOL, "connectors": [{
            "item": {"id": self.connection["catalog_id"], "available": True},
            "contract_sha256": self.connection["contract_sha256"],
            "operations": [{
                "name": name, "risk": "read", "mode": mode, "capability": "files",
                "provider": provider or fixture["catalog_id"], "description": "Read public data.",
                "inputSchema": {"type": "object", "required": list(self.arguments), "additionalProperties": False,
                                "properties": {key: {} for key in self.arguments}},
            }],
        }]}
        self.resolve = AsyncMock(return_value=CentralToolScope(self.recipient, (CentralToolConnection(self.connection),)))
        self.source = CentralReadToolSource(self.client, resolve=self.resolve, definition_factory=lambda name, *_: name)
        (self.name,) = await self.source.discover(self.context)
        self.invoke_result(fixture["data"])

    def invoke_result(self, data, *, echo=True, provider_status=200, status="succeeded"):
        async def invoke(recipient, connection, *, invocation_id, operation, arguments):
            self.assertEqual(recipient, self.recipient)
            self.assertEqual(connection, self.connection)
            self.assertIn(operation, connection["operations"])
            self.assertEqual(arguments, self.arguments)
            return {
                "invocation_id": invocation_id if echo else "foreign-invocation", "status": status,
                "result_available": status == "succeeded", "result": {"data": data, "provider_status": provider_status},
            }
        self.client.invoke.side_effect = invoke

    async def read(self, **options):
        return await self.source.call_tool(self.name, self.arguments, self.context, **options)

    def take(self, result):
        return self.source.verified_result_attributions(self.name, self.arguments, result, self.context)

    async def test_publishes_static_source_and_validated_aurora_times_out_of_band(self):
        for fixture in (_SWISS, _AURORA):
            with self.subTest(fixture=fixture["catalog_id"]):
                await self.make_source(fixture)
                result = await self.read()
                self.assertEqual(result, fixture["data"])
                self.assertEqual(json.loads(json.dumps(result)), fixture["data"])
                self.assertEqual(self.take(result), (fixture["credit"],))
                self.assertEqual(self.take(result), ())
                self.assertEqual(self.take(await self.read()), (fixture["credit"],))
                legacy = await self.read(mcp_errors=False)
                self.assertIs(type(legacy), dict)
                self.assertEqual(legacy, fixture["data"])
                self.assertEqual(self.take(legacy), ())

    async def test_rejects_spoofed_result_source_catalog_provider_and_operation(self):
        for changes in ({"source_url": "https://example.invalid/"}, {"attribution": "Spoofed"},
                        {"projection": "Unreviewed projection"}, {"forecast_time": "untrusted time"},
                        {"forecast_time": "2026-12-14T03:37:00Z"}, {"model_value": True}, {"isError": True}):
            with self.subTest(fields=changes):
                await self.make_source(_AURORA)
                modified = {**_AURORA["data"], **changes}
                self.invoke_result(modified)
                result = await self.read()
                self.assertEqual(result, modified)
                self.assertEqual(self.take(result), ())
        for options in ({"catalog_id": "wrong-catalog"}, {"provider": "wrong-provider"},
                        {"operation": "files.aurora.any_other.read"}, {"mode": "untyped"}):
            with self.subTest(binding=options):
                await self.make_source(_AURORA, **options)
                self.assertEqual(self.take(await self.read()), ())

    async def test_failed_revoked_and_misdirected_invocations_cannot_publish(self):
        await self.make_source(_AURORA)
        self.invoke_result(_AURORA["data"], status="failed")
        failure = await self.read()
        self.assertTrue(ToolResult.from_wire(failure).is_error)
        self.assertEqual(self.take(failure), ())
        self.invoke_result(_AURORA["data"], provider_status=503)
        self.assertEqual(self.take(await self.read()), ())
        self.invoke_result(_AURORA["data"], echo=False)
        wrong = await self.read()
        self.assertTrue(ToolResult.from_wire(wrong).is_error)
        self.assertEqual(self.take(wrong), ())
        self.invoke_result(_AURORA["data"])
        self.resolve.side_effect = [self.resolve.return_value, None]
        revoked = await self.read()
        self.assertTrue(ToolResult.from_wire(revoked).is_error)
        self.assertEqual(self.take(revoked), ())

    async def test_exact_result_arguments_context_and_executor_are_required(self):
        await self.make_source(_AURORA)
        source, name, context, arguments = self.source, self.name, self.context, self.arguments
        result = await self.read()
        self.assertEqual(self.take(dict(result)), ())
        self.assertEqual(self.take(copy(result)), ())
        self.assertEqual(source.verified_result_attributions(name, arguments, result, object()), ())
        self.assertEqual(source.verified_result_attributions("another-tool", arguments, result, context), ())
        self.assertEqual(source.verified_result_attributions(name, {**arguments, "latitude": 61}, result, context), ())
        second_source = CentralReadToolSource(self.client, resolve=self.resolve, definition_factory=lambda name, *_: name)
        self.assertEqual(second_source.verified_result_attributions(name, arguments, result, context), ())
        result["model_value"] = 92
        self.assertEqual(self.take(result), ())
        result["model_value"] = _AURORA["data"]["model_value"]
        self.assertEqual(self.take(result), (_AURORA["credit"],))

    async def test_final_credit_checks_the_original_grant_generation(self):
        await self.make_source(_AURORA)
        result = await self.read()
        self.assertEqual(self.take(result), (_AURORA["credit"],))
        check = self.source.reauthorize_result_attributions
        await check(self.name, self.arguments, result, self.context)
        self.connection["grant_revision"] += 1
        with self.assertRaises(PermissionError):
            await check(self.name, self.arguments, result, self.context)

    async def test_final_credit_checks_the_broker_even_when_host_grant_is_stale(self):
        for change in ({"status": "revoked"}, {"grant_revision": 4}):
            with self.subTest(change=change):
                await self.make_source(_AURORA)
                result = await self.read()
                self.assertEqual(self.take(result), (_AURORA["credit"],))
                self.client.status.return_value = {**self.connection, **change}
                with self.assertRaises(PermissionError):
                    await self.source.reauthorize_result_attributions(self.name, self.arguments, result, self.context)
                self.client.status.assert_awaited_once_with(self.recipient, self.connection["id"])
                self.client.catalog.assert_awaited_with(fresh=True)
                self.assertEqual(self.client.invoke.await_count, 1)
