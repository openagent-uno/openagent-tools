"""The Python host API authorizes local bindings before handing off to IPC."""
from base64 import urlsafe_b64decode
from contextlib import asynccontextmanager
from copy import deepcopy
from datetime import datetime, timedelta, timezone
import unittest
from unittest.mock import patch

from openagent_connectors import (
    CentralConnectorClient,
    CentralReadToolSource,
    CentralRecipient,
    CentralToolConnection,
    CentralToolScope,
    ConnectorError,
    new_create_attempt_id,
    new_timed_create_attempt_id,
    reconcile_connection,
)
from openagent_connectors.accounts import CentralAccountManager


READ = "files.fixture.list"
WRITE = "files.fixture.create"
PROTOCOL = "openagent-connectors-central/v1"
CONTRACT = "a" * 64


def operation(name, risk):
    schema = {"type": "object", "properties": {"connection_id": {"type": "string"}}, "required": ["connection_id"]}
    return {"name": name, "risk": risk, "description": name, "inputSchema": schema}


def catalog(revision=2):
    now = datetime.now(timezone.utc)
    return {
        "protocol": PROTOCOL, "revision": revision, "issued_at": now.isoformat(),
        "expires_at": (now + timedelta(minutes=5)).isoformat(),
        "connectors": [{
            "item": {"id": "fixture", "available": True, "auth": "oauth", "readTools": [READ]}, "contract_sha256": CONTRACT,
            "operations": [operation(READ, "read"), operation(WRITE, "write")],
        }],
    }


def connection(recipient, handle="account-one"):
    return {
        "protocol": PROTOCOL, "id": handle, "recipient": recipient.to_wire(),
        "contract_sha256": CONTRACT, "operations": [READ, WRITE], "grant_revision": 1,
        "catalog_id": "fixture", "status": "connected",
    }


class Runner:
    def __init__(self, recipient):
        self.catalog = catalog()
        self.connection = connection(recipient)
        self.calls = []
        self.on_invoke = lambda: None

    async def call(self, method, params=None):
        self.calls.append((method, params))
        if method == "central.catalog":
            return deepcopy(self.catalog)
        if method == "central.register":
            return {"installation": "fixture-installation"}
        if method == "central.resource_input":
            return {"key": "resource_id", "label": "Resource identifier", "max_length": 36}
        if method == "central.create":
            return dict(self.connection, operations=list(params["operations"]))
        if method == "central.cancel_create":
            return {"canceled": True, "connection_id": self.connection["id"]}
        if method == "central.invoke":
            self.on_invoke()
            return {"invocation_id": params["request"]["invocation_id"], "status": "succeeded",
                    "result_available": True, "result": {"data": {"items": [1]}}}
        raise AssertionError(method)


class MemoryBinding:
    def __init__(self):
        self.current = None

    async def load(self):
        return self.current

    async def save(self, current):
        self.current = current

    async def delete(self):
        self.current = None


class MemoryStore:
    def __init__(self):
        self.bindings = {}
        self.on_open = lambda: None

    @asynccontextmanager
    async def account(self, owner, catalog_id):
        self.on_open()
        yield self.bindings.setdefault((owner, catalog_id), MemoryBinding())


class CentralConnectorTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.owner = CentralRecipient("tenant", "owner")
        self.other = CentralRecipient("tenant", "other")
        self.client = CentralConnectorClient("test-runner", identity_file="unused", product="host",
                                             name="Fixture", origin="https://fixture.invalid",
                                             trust_keys_file="unused")
        self.runner = Runner(self.owner)
        self.client._runner = self.runner

    async def test_timed_enrollment_is_an_opt_in_wire_format(self):
        with patch("openagent_connectors.central.time", return_value=1_800_000_000):
            attempt = new_timed_create_attempt_id()
        self.assertRegex(attempt, r"^t1\.[A-Za-z0-9_-]{54}$")
        raw = urlsafe_b64decode(attempt.removeprefix("t1.") + "==")
        self.assertEqual(len(raw), 40)
        self.assertEqual(int.from_bytes(raw[:8], "big"), 1_800_000_000)
        await self.client.create(self.owner, catalog_id="fixture", contract_sha256=CONTRACT,
                                 operations=[READ], attempt_id=attempt)
        self.assertEqual(self.runner.calls[-1][1]["attempt_id"], attempt)
        await self.client.cancel_create(self.owner, catalog_id="fixture", contract_sha256=CONTRACT,
                                        attempt_id=attempt)
        self.assertEqual(self.runner.calls[-1][1]["attempt_id"], attempt)
        self.assertRegex(new_create_attempt_id(), r"^[A-Za-z0-9_-]{43}$")

    async def test_enrollment_attempt_and_cancel_use_exact_scoped_payloads(self):
        attempt = new_create_attempt_id()
        self.assertRegex(attempt, r"^[A-Za-z0-9_-]{43}$")
        await self.client.create(self.owner, catalog_id="fixture", contract_sha256=CONTRACT,
                                 operations=[READ], config={"identifier": "fixture-item"}, attempt_id=attempt)
        self.assertEqual(self.runner.calls[-1], ("central.create", {
            "catalog_id": "fixture", "contract_sha256": CONTRACT, "recipient": self.owner.to_wire(),
            "operations": (READ,), "config": {"identifier": "fixture-item"}, "attempt_id": attempt,
        }))
        self.runner.calls.clear()
        ended = await self.client.cancel_create(self.owner, catalog_id="fixture", contract_sha256=CONTRACT,
                                                attempt_id=attempt)
        self.assertEqual(ended, {"canceled": True, "connection_id": "account-one"})
        self.assertEqual(self.runner.calls, [("central.cancel_create", {
            "catalog_id": "fixture", "contract_sha256": CONTRACT, "recipient": self.owner.to_wire(),
            "attempt_id": attempt,
        })])

    async def test_new_enrollment_passes_only_host_approved_configuration(self):
        store = MemoryStore()
        manager = CentralAccountManager(self.client, store, lambda owner: CentralRecipient("tenant", owner))
        selection = {"resource": {"id": "selected"}}
        store.on_open = lambda: selection["resource"].update(id="changed")
        self.assertEqual(await manager.begin("owner", "fixture", config=selection),
                         {"catalogId": "fixture", "status": "connected"})
        create_calls = [params for method, params in self.runner.calls if method == "central.create"]
        self.assertEqual(create_calls, [{"catalog_id": "fixture", "contract_sha256": CONTRACT,
                                         "recipient": self.owner.to_wire(), "operations": (READ,),
                                         "config": {"resource": {"id": "selected"}}}])
        await manager.begin("owner", "fixture", config={"resource_id": "replacement"})
        self.assertEqual(sum(method == "central.create" for method, _ in self.runner.calls), 1)

        # A stale or mis-keyed host store cannot use setup to adopt another owner's grant.
        store.bindings[("other", "fixture")] = store.bindings[("owner", "fixture")]
        with self.assertRaisesRegex(ConnectorError, "invalid_recipient"):
            await manager.begin("other", "fixture", config={"resource_id": "selected"})
        self.assertEqual(sum(method == "central.create" for method, _ in self.runner.calls), 1)

    async def test_enrollment_default_omits_configuration_on_the_wire(self):
        manager = CentralAccountManager(self.client, MemoryStore(), lambda owner: CentralRecipient("tenant", owner))
        await manager.begin("owner", "fixture")
        create, = [params for method, params in self.runner.calls if method == "central.create"]
        self.assertNotIn("config", create)

    async def test_catalog_cache_rejects_rollback_and_same_revision_drift(self):
        first = await self.client.catalog()
        first["connectors"].clear()
        self.assertEqual(len((await self.client.catalog())["connectors"]), 1)
        self.runner.catalog["connectors"][0]["item"]["available"] = False
        with self.assertRaisesRegex(ConnectorError, "central_catalog_rollback"):
            await self.client.catalog(fresh=True)
        self.runner.catalog = catalog(revision=1)
        with self.assertRaisesRegex(ConnectorError, "central_catalog_rollback"):
            await self.client.catalog()

    async def test_invocation_binds_owner_operation_and_approval(self):
        grant = await self.client.create(self.owner, catalog_id="fixture", contract_sha256=CONTRACT,
                                         operations=(READ, WRITE))
        with self.assertRaisesRegex(ConnectorError, "invalid_recipient"):
            await self.client.invoke(self.other, grant, invocation_id="read", operation=READ, arguments={})
        with self.assertRaisesRegex(ConnectorError, "approval_required"):
            await self.client.invoke(self.owner, grant, invocation_id="write", operation=WRITE, arguments={})
        with self.assertRaisesRegex(ConnectorError, "invocation_not_admitted"):
            await self.client.invoke(self.owner, grant, invocation_id="read", operation=READ,
                                     arguments={"connection_id": "untrusted"})
        self.assertFalse(any(method == "central.invoke" for method, _ in self.runner.calls))
        result = await self.client.invoke(self.owner, grant, invocation_id="read", operation=READ, arguments={})
        self.assertTrue(result["result_available"])
        _, sent = self.runner.calls[-1]
        self.assertEqual(sent["connection_id"], grant["id"])
        self.assertEqual(sent["request"]["recipient"], self.owner.to_wire())
        self.assertEqual(sent["request"]["arguments"], {"connection_id": grant["id"]})

    async def test_read_source_filters_writes_rebinds_owner_and_fences_revocation(self):
        grants = [CentralToolConnection(connection(self.owner), "First"),
                  CentralToolConnection(connection(self.owner, "account-two"), "Second"),
                  CentralToolConnection(connection(self.other, "different-owner"))]

        async def resolve(context):
            return CentralToolScope(context, tuple(grants))

        source = CentralReadToolSource(self.client, resolve=resolve,
                                       definition_factory=lambda name, text, schema: (name, text, schema))
        definitions = await source.discover(self.owner)
        self.assertEqual(len(definitions), 2)
        self.assertNotEqual(definitions[0][0], definitions[1][0])
        name = definitions[0][0]
        self.assertNotIn("account-one", name)
        self.assertNotIn("connection_id", definitions[0][2]["properties"])
        self.assertNotIn("connection_id", definitions[0][2]["required"])
        denied = {"error": "invocation_not_admitted", "isError": True,
                  "content": [{"type": "text", "text": "invocation_not_admitted"}],
                  "structuredContent": {"error": "invocation_not_admitted"}}
        self.assertEqual(await source.call_tool(name, {}, self.other), denied)
        self.assertEqual(await source.call_tool(name, {"connection_id": "account-one"}, self.owner), denied)
        self.assertEqual(await source.call_tool(name, {}, self.owner), {"items": [1]})
        self.runner.on_invoke = lambda: grants.pop(0)
        self.assertEqual(await source.call_tool(name, {}, self.owner), denied)

    def test_reconciliation_rejects_expanded_changed_or_reactivated_grants(self):
        old = dict(connection(self.owner), operations=[READ])
        self.assertEqual(reconcile_connection(old, dict(old, status="disconnected"))["status"], "disconnected")
        for changed in (dict(old, operations=[READ, WRITE]), dict(old, id="other"), dict(old, grant_revision=0)):
            with self.assertRaisesRegex(ConnectorError, "grant_changed"):
                reconcile_connection(old, changed)
        with self.assertRaisesRegex(ConnectorError, "grant_changed"):
            reconcile_connection(dict(old, status="revoked"), old)
