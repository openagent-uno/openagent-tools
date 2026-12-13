import unittest
from unittest.mock import AsyncMock, patch

from openagent_connectors import CentralConnectorClient, CentralRecipient, ConnectorError


class CentralElicitationClientTests(unittest.IsolatedAsyncioTestCase):
    async def test_host_opt_in_is_explicit_and_decision_uses_pinned_connection(self):
        client = CentralConnectorClient(
            "unused", identity_file="unused-identity", product="fixture", name="fixture",
            origin="https://fixture.example", trust_keys_file="unused-keys",
        )
        recipient = CentralRecipient("workspace", "owner")
        connection = {
            "protocol": "openagent-connectors-central/v1", "id": "connection", "catalog_id": "fixture",
            "contract_sha256": "a" * 64, "recipient": recipient.to_wire(),
            "operations": ["files.fixture.list"], "grant_revision": 7, "status": "connected",
        }
        catalog = {
            "protocol": connection["protocol"],
            "connectors": [{
                "item": {"id": connection["catalog_id"], "available": True},
                "contract_sha256": connection["contract_sha256"],
                "operations": [{"name": connection["operations"][0], "risk": "read", "inputSchema": {}}],
            }],
        }
        method = AsyncMock()
        with patch.object(client._runner, "call", method), patch.object(client, "catalog", AsyncMock(return_value=catalog)):
            kwargs = {"invocation_id": "invocation", "operation": connection["operations"][0], "arguments": {}}
            await client.invoke(recipient, connection, **kwargs)
            self.assertNotIn("elicitation", method.await_args.args[1]["request"])
            await client.invoke(recipient, connection, **kwargs, elicitation="form-v1")
            self.assertEqual(method.await_args.args[1]["request"]["elicitation"], "form-v1")
            await client.interactive_invocation(recipient, connection["id"], "invocation")
            self.assertEqual(method.await_args.args[0], "central.interactive_invocation")
            await client.decide_elicitation(
                recipient, connection, invocation_id="invocation", elicitation_id="form",
                decision={"action": "accept", "option_id": "once"},
            )
            method.assert_awaited_with("central.decide_elicitation", {
                "connection_id": "connection", "invocation_id": "invocation",
                "request": {
                    "recipient": recipient.to_wire(), "contract_sha256": "a" * 64, "grant_revision": 7,
                    "elicitation_id": "form", "decision": {"action": "accept", "option_id": "once"},
                },
            })
            before = method.await_count
            with self.assertRaises(ConnectorError):
                await client.decide_elicitation(
                    CentralRecipient("workspace", "stranger"), connection,
                    invocation_id="invocation", elicitation_id="form", decision={"action": "cancel"},
                )
            self.assertEqual(method.await_count, before)
