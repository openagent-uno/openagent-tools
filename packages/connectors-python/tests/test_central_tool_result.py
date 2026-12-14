import unittest
from unittest.mock import AsyncMock

from openagent_connectors import CentralReadToolSource, CentralRecipient, CentralToolConnection, CentralToolScope
from openagent_connectors.central import CentralConnectorClient
from openagent_connectors.runner import ConnectorError
from openagent_tool_protocol import ToolResult


class CentralToolResultTest(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        protocol = "openagent-connectors-central/v1"
        self.recipient = CentralRecipient("workspace-a", "actor-a")
        self.connection = {
            "protocol": protocol,
            "id": "connection-a",
            "catalog_id": "market-data",
            "contract_sha256": "a" * 64,
            "recipient": self.recipient.to_wire(),
            "operations": ["data.market.price.get"],
            "grant_revision": 1,
            "status": "connected",
        }
        self.input_schema = {
            "type": "object",
            "properties": {name: {"type": "array"} for name in ("ids", "currencies")},
            "required": ["connection_id", "ids", "currencies"],
            "additionalProperties": False,
        }
        self.client = AsyncMock(spec=CentralConnectorClient)
        self.client.catalog.return_value = {"protocol": protocol, "connectors": [{
            "item": {"id": "market-data", "available": True},
            "contract_sha256": self.connection["contract_sha256"],
            "operations": [{
                "name": "data.market.price.get", "risk": "read", "description": "Read a quoted price.",
                "inputSchema": self.input_schema,
            }],
        }]}
        self.resolve = AsyncMock(return_value=CentralToolScope(self.recipient, (CentralToolConnection(self.connection),)))
        self.source = CentralReadToolSource(self.client, resolve=self.resolve,
                                            definition_factory=lambda name, description, schema: (name, schema))
        ((self.name, schema),) = await self.source.discover("owner")
        self.assertEqual(schema["required"], ["ids", "currencies"])
        self.arguments = {"ids": ["fixture"], "currencies": ["usd"]}

    def assert_failure(self, result, expected):
        parsed = ToolResult.from_wire(result)
        self.assertTrue(parsed.is_error)
        self.assertEqual(parsed.structured_content, expected)
        self.assertEqual(parsed.extra, expected)

    async def test_rejects_missing_or_unknown_root_fields_before_broker_call(self):
        for arguments in ({"vs_currencies": ["usd"]}, {**self.arguments, "provider": "fixture"}, {}):
            with self.subTest(arguments=arguments):
                result = await self.source.call_tool(self.name, arguments, "owner")
                self.assert_failure(result, {"error": "invalid_arguments"})
                self.assertNotIn("vs_currencies", result["content"][0]["text"])
        self.client.invoke.assert_not_awaited()

    async def test_reports_broker_failure_as_error_and_does_not_change_success(self):
        self.client.invoke.return_value = {"status": "failed", "result_available": False}
        failure = await self.source.call_tool(self.name, self.arguments, "owner")
        self.assert_failure(failure, {"error": "connector_result_unavailable", "status": "failed"})
        self.client.invoke.side_effect = ConnectorError("rate_limited")
        rate_limited = await self.source.call_tool(self.name, self.arguments, "owner")
        self.assert_failure(rate_limited, {"error": "rate_limited"})
        self.client.invoke.side_effect = None
        data = {"fixture": {"usd": 15}}
        self.client.invoke.return_value = {"status": "succeeded", "result_available": True, "result": {"data": data}}
        self.assertEqual(await self.source.call_tool(self.name, self.arguments, "owner"), data)
        self.assertEqual(self.client.invoke.await_args.kwargs["arguments"], self.arguments)

    async def test_allows_pattern_fields_and_keeps_reservation_and_revocation(self):
        self.input_schema["patternProperties"] = {"^extra_": {"type": "string"}}
        self.client.invoke.return_value = {"status": "succeeded", "result_available": True, "result": {"data": "fixture"}}
        arguments = {**self.arguments, "extra_region": "fixture"}
        self.assertEqual(await self.source.call_tool(self.name, arguments, "owner"), "fixture")
        self.assertEqual(self.client.invoke.await_args.kwargs["arguments"], arguments)
        self.client.invoke.reset_mock()
        reserved = await self.source.call_tool(self.name, {**arguments, "connection_id": "other"}, "owner")
        self.assert_failure(reserved, {"error": "invocation_not_admitted"})
        self.client.invoke.assert_not_awaited()
        self.resolve.side_effect = [self.resolve.return_value, None]
        revoked = await self.source.call_tool(self.name, arguments, "owner")
        self.assert_failure(revoked, {"error": "invocation_not_admitted"})
