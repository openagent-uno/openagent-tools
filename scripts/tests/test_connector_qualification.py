"""Receipt-binding regressions, not real artifact or native qualification.

Source, payload and log verification are mocked ONLY to isolate receipt binding.
The synthetic archive has no executable; no provider or subprocess is invoked.
"""
import importlib.util
import io
import json
import copy
from pathlib import Path
import tarfile
import tempfile
import unittest
from urllib.request import HTTPRedirectHandler
from unittest.mock import patch


SPEC = importlib.util.spec_from_file_location(
    "connector_qualification", Path(__file__).resolve().parents[1] / "qualify_connectors.py"
)
QUALIFIER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(QUALIFIER)
REMOTE_SPEC = importlib.util.spec_from_file_location(
    "connector_remote_qualification", Path(__file__).resolve().parents[1] / "qualify_connectors_remote.py"
)
REMOTE = importlib.util.module_from_spec(REMOTE_SPEC)
REMOTE_SPEC.loader.exec_module(REMOTE)


class PublicClosureTransportTests(unittest.TestCase):
    def test_fetch_carries_token_only_to_pinned_github_metadata(self):
        repo, tag, _ = REMOTE.PUBLIC_BASELINES[0]
        metadata = f"https://api.github.com/repos/openagent-uno/{repo}/releases/tags/{tag}"
        asset = f"https://github.com/openagent-uno/{repo}/releases/download/{tag}/manifest.json"

        with patch.object(REMOTE.urllib.request, "urlopen", side_effect=[io.BytesIO(b"{}"), io.BytesIO(b"{}")]) as open_url:
            self.assertEqual(REMOTE.fetch(metadata, release_metadata_token="fixture-token"), b"{}")
            request = open_url.call_args.args[0]
            self.assertEqual(request.get_header("Authorization"), "Bearer fixture-token")
            redirected = HTTPRedirectHandler().redirect_request(request, None, 302, "", {}, asset)
            self.assertFalse(redirected.has_header("Authorization"))
            self.assertEqual(REMOTE.fetch(asset), b"{}")
            self.assertFalse(open_url.call_args.args[0].has_header("Authorization"))
            with self.assertRaises(ValueError):
                REMOTE.fetch(asset, release_metadata_token="fixture-token")
            self.assertEqual(open_url.call_count, 2)


class ProtocolQualificationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="connector-protocol-fixture-")
        self.addCleanup(temporary.cleanup)
        self.source = Path(temporary.name)
        self.legacy = self.source / "legacy"
        self.legacy.mkdir()
        self.current = self.source / "current"
        self.pyproject = self.source / "packages/connectors-python/pyproject.toml"
        self.pyproject.parent.mkdir(parents=True)

    def write_version(self, version):
        self.pyproject.write_text(f'[project]\ndependencies = ["openagent-tool-protocol=={version}"]\n')

    def test_sdk_pin_keeps_candidate_wheel_out_of_legacy_environment(self):
        self.write_version("1.0.0b2")
        body = b"fixture-sdk-wheel"
        with patch.object(REMOTE, "fetch", return_value=body) as fetch, \
             patch.object(REMOTE, "SDK_PROTOCOL_SHA", REMOTE.sha(body)):
            path, metadata = REMOTE.sdk_protocol_wheel(self.source, self.legacy, self.current)
        fetch.assert_called_once_with(REMOTE.SDK_PROTOCOL_URL, limit=1 << 20)
        self.assertEqual(path.parent, self.current)
        self.assertEqual(path.read_bytes(), body)
        self.assertEqual(metadata["sha256"], REMOTE.sha(body))
        self.assertEqual(list(self.legacy.iterdir()), [])

    def test_legacy_pin_uses_verified_legacy_wheel(self):
        self.write_version("1.0.0b1")
        body = b"fixture-legacy-wheel"
        expected = self.legacy / REMOTE.LEGACY_PROTOCOL
        expected.write_bytes(body)
        with patch.object(REMOTE, "fetch") as fetch, \
             patch.object(REMOTE, "LEGACY_PROTOCOL_SHA", REMOTE.sha(body)):
            path, _ = REMOTE.sdk_protocol_wheel(self.source, self.legacy, self.current)
        fetch.assert_not_called()
        self.assertEqual(path, expected)
        self.assertFalse(self.current.exists())

    def test_sdk_pin_refuses_unknown_or_substituted_wheel(self):
        self.write_version("1.0.0b3")
        with self.assertRaisesRegex(ValueError, "exactly reviewed"):
            REMOTE.sdk_protocol_wheel(self.source, self.legacy, self.current)
        self.write_version("1.0.0b2")
        with patch.object(REMOTE, "fetch", return_value=b"substituted-wheel"):
            with self.assertRaisesRegex(ValueError, "wheel digest differs"):
                REMOTE.sdk_protocol_wheel(self.source, self.legacy, self.current)
        self.assertFalse(self.current.exists())

    def test_workflow_toolchain_uses_one_reviewed_exact_pin(self):
        module = self.source / "packages/connectors/go.mod"
        module.parent.mkdir(parents=True)
        module.write_text("go 1.26.0\n\ntoolchain go1.26.12\n")
        self.assertEqual(REMOTE.source_go_toolchain(self.source), "go1.26.12")
        for bad in ("toolchain go1.26\n", "toolchain go1.26.9\ntoolchain go1.26.12\n"):
            module.write_text(bad)
            with self.assertRaisesRegex(ValueError, "exact Go toolchain"):
                REMOTE.source_go_toolchain(self.source)


class SchemaAssetTests(unittest.TestCase):
    def test_central_schema_asset_must_match_the_committed_bytes(self):
        schema = b'{"title":"protocol fixture"}'
        files = {
            "packages/connectors/go.mod": b"toolchain go1.26.9\n",
            "packages/connectors/catalog.go": b'const Version = "0.1.17"\n',
            QUALIFIER.CENTRAL_SCHEMA_SOURCE: schema,
        }
        source = io.BytesIO()
        with tarfile.open(fileobj=source, mode="w") as archive:
            for name, body in files.items():
                entry = tarfile.TarInfo(name)
                entry.size = len(body)
                archive.addfile(entry, io.BytesIO(body))
        sources = {path: QUALIFIER.digest(body) for path, body in files.items()}
        source_digest = QUALIFIER.digest(json.dumps(sources, sort_keys=True, separators=(",", ":")).encode())
        manifest = {"source_commit": "1" * 40, "source_sha256": source_digest, "go_toolchain": "go1.26.9",
                    "version": "0.1.17", "files": {QUALIFIER.CENTRAL_SCHEMA_ASSET: {"sha256": QUALIFIER.digest(schema)}}}
        with patch.object(QUALIFIER.subprocess, "check_output", return_value=source.getvalue()):
            QUALIFIER.verify_source(manifest)
            manifest["files"][QUALIFIER.CENTRAL_SCHEMA_ASSET]["sha256"] = "0" * 64
            with self.assertRaisesRegex(ValueError, "central schema differs"):
                QUALIFIER.verify_source(manifest)


class ReceiptBindingTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="connector-receipt-fixture-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        catalog = [
            {"id": "synthetic", "available": True},
            {"id": "custom-mcp", "available": True, "nativeKind": "custom_mcp"},
        ]
        catalog_bytes = self.write("catalog.json", catalog)
        manifest = {
            "format": 1, "version": "0.1.4", "source_commit": "1" * 40,
            "source_sha256": "2" * 64, "go_toolchain": "go1.26.9",
            "dirty_snapshot": False, "release_status": "development-unqualified",
            "files": {"catalog.json": {"bytes": len(catalog_bytes), "sha256": QUALIFIER.digest(catalog_bytes)}},
        }
        self.original_manifest = self.write("manifest.json", manifest)
        # This fake archive exercises only the exact manifest receipt binding.
        bundle_manifest = b'{"fixture":"not an executable bundle"}\n'
        with tarfile.open(self.root / "openagent-connectors-0.1.4-linux-x64.tar.gz", "w:gz") as archive:
            entry = tarfile.TarInfo("manifest.json")
            entry.size = len(bundle_manifest)
            archive.addfile(entry, io.BytesIO(bundle_manifest))
        self.write("artifacts.json", {
            "source_commit": manifest["source_commit"], "source_sha256": manifest["source_sha256"],
            "go_toolchain": manifest["go_toolchain"], "dirty_snapshot": False,
            "archives": sorted(QUALIFIER.PLATFORMS), "verified_binaries": 12,
        })
        self.consumer = {
            "source_commit": manifest["source_commit"], "adapter": manifest["version"],
            "native_runner_toolchain": manifest["go_toolchain"], "native": "linux-x64",
            "native_catalog": 2, "python_catalog": 1, "available_connectors": 1,
            "mcp_surface_import": True, "broker_network_calls": 0,
            "catalog_sha256": QUALIFIER.digest(catalog_bytes),
            "bundle_manifest_sha256": QUALIFIER.digest(bundle_manifest),
        }
        self.write("consumer.json", self.consumer)
        self.broker = {
            "source_commit": manifest["source_commit"], "native": "linux-x64",
            "health": 200, "readiness": 503, "enrollment": "qa", "unsigned_start": 401,
            "real_provider_grants": 0, "production_secret_reads": 0,
        }
        self.write("broker.json", self.broker)

    def write(self, name, value):
        data = (json.dumps(value) + "\n").encode()
        (self.root / name).write_bytes(data)
        return data

    def assert_rejected(self, reason):
        with patch.object(QUALIFIER, "verify_source"), \
             patch.object(QUALIFIER, "verify_payloads"), \
             patch.object(QUALIFIER, "verify_logs", return_value={}):
            with self.assertRaisesRegex(ValueError, reason):
                QUALIFIER.qualify(
                    self.root, self.root / "race.log", self.root / "vet.log", self.root / "vulnerability.log",
                    self.root / "artifacts.json", self.root / "consumer.json", self.root / "broker.json",
                )
        self.assertFalse((self.root / "qualification.json").exists())
        self.assertFalse((self.root / "SHA256SUMS").exists())
        self.assertEqual((self.root / "manifest.json").read_bytes(), self.original_manifest)

    def test_rejects_broker_receipt_for_another_native_target(self):
        self.broker["native"] = "darwin-arm64"
        self.write("broker.json", self.broker)
        self.assert_rejected("native broker receipt incomplete")

    def test_rejects_substituted_catalog_digest_even_when_counts_match(self):
        self.consumer["catalog_sha256"] = "3" * 64
        self.write("consumer.json", self.consumer)
        self.assert_rejected("consumer catalog identity mismatch")

    def test_rejects_substituted_native_bundle_manifest(self):
        self.consumer["bundle_manifest_sha256"] = "4" * 64
        self.write("consumer.json", self.consumer)
        self.assert_rejected("native consumer bundle identity mismatch")


class CalendarMailMetadataTests(unittest.TestCase):
    def google_tools(self):
        rows = []
        for operation, scope, risk in (
                ("calendars.list", "calendar.calendarlist.readonly", "read"),
                ("calendars.get", "calendar.calendarlist.readonly", "read"),
                ("events.list", "calendar.events", "read"),
                ("events.get", "calendar.events", "read"),
                ("events.create", "calendar.events", "write"),
                ("events.update", "calendar.events", "write"),
                ("events.delete", "calendar.events", "destructive")):
            properties = {"connection_id": {"type": "string"}, "provider": {"enum": ["google_calendar"]}}
            required = []
            if operation.endswith((".update", ".delete")):
                properties["etag"] = {"type": "string"}
                required.append("etag")
            if operation.endswith((".create", ".update")):
                properties["body"] = {"type": "object", "additionalProperties": False}
                required.append("body")
            rows.append({"name": "files.google_calendar." + operation, "provider": "google_calendar",
                "capability": "files", "mode": "typed", "risk": risk,
                "required_scopes": ["https://www.googleapis.com/auth/" + scope], "retry": {"max_attempts": 1},
                "inputSchema": {"type": "object", "additionalProperties": False,
                                "properties": properties, "required": required}})
        return rows

    def mail_tools(self):
        rows = []
        for operation, scope, risk in (
                ("folders.list", "Mail.ReadBasic", "read"), ("folders.get", "Mail.ReadBasic", "read"),
                ("messages.list", "Mail.Read", "read"), ("messages.get", "Mail.Read", "read"),
                ("attachments.list", "Mail.Read", "read"), ("attachments.get", "Mail.Read", "read"),
                ("drafts.create", "Mail.ReadWrite", "draft"), ("drafts.update", "Mail.ReadWrite", "draft"),
                ("messages.send", "Mail.Send", "publish")):
            properties = {"connection_id": {"type": "string"}, "provider": {"const": "outlook_mail"}}
            required = []
            if operation == "drafts.update":
                properties["etag"] = {"type": "string"}
                required.append("etag")
            if operation.startswith("drafts."):
                properties["body"] = {"type": "object", "additionalProperties": False}
                required.append("body")
            rows.append({"name": "outreach.outlook_mail." + operation, "provider": "outlook_mail",
                "capability": "outreach", "mode": "typed", "risk": risk,
                "required_scopes": [scope], "retry": {"max_attempts": 1},
                "inputSchema": {"type": "object", "additionalProperties": False,
                                "properties": properties, "required": required}})
        return rows

    def test_closed_calendar_schema_scope_and_conflict_guards_are_required(self):
        self.assertEqual(REMOTE.verify_calendar_mail_tools("google-calendar", self.google_tools())["operations"], 7)
        for mutation in ("scope", "raw", "retry", "open", "etag", "body"):
            with self.subTest(mutation=mutation):
                rows = self.google_tools()
                update = next(row for row in rows if row["name"].endswith("events.update"))
                if mutation == "scope":
                    update["required_scopes"] = ["https://www.googleapis.com/auth/calendar"]
                elif mutation == "raw":
                    update["mode"] = "raw"
                elif mutation == "retry":
                    update["retry"]["max_attempts"] = 2
                elif mutation == "open":
                    update["inputSchema"]["additionalProperties"] = True
                elif mutation == "etag":
                    update["inputSchema"]["required"].remove("etag")
                elif mutation == "body":
                    update["inputSchema"]["properties"]["body"]["additionalProperties"] = True
                with self.assertRaises(ValueError):
                    REMOTE.verify_calendar_mail_tools("google-calendar", rows)

    def test_default_mail_scope_does_not_authorize_send_or_allow_scope_substitution(self):
        rows = self.mail_tools()
        default = [row for row in rows if not row["name"].endswith("messages.send")]
        self.assertEqual(REMOTE.verify_calendar_mail_tools("outlook-mail", default)["operations"], 8)
        self.assertEqual(REMOTE.verify_calendar_mail_tools("outlook-mail", rows, send_authorized=True)["operations"], 9)
        with self.assertRaises(ValueError):
            REMOTE.verify_calendar_mail_tools("outlook-mail", rows)
        with self.assertRaises(ValueError):
            REMOTE.verify_calendar_mail_tools("outlook-mail", default, send_authorized=True)
        rows[-1]["required_scopes"] = ["Mail.ReadWrite"]
        with self.assertRaises(ValueError):
            REMOTE.verify_calendar_mail_tools("outlook-mail", rows, send_authorized=True)


HISTORICAL_BASE_FIXTURE = frozenset({
    "atlassian", "billingbear", "clickup", "exa", "firecrawl", "github", "gmail",
    "google-analytics", "google-drive", "imap_smtp", "notion", "pipeboard", "postiz",
    "retired-connector-fixture", "shopify", "slack-import",
})
HISTORICAL_BASE_FIXTURE_SHA256 = REMOTE.sha(
    json.dumps(sorted(HISTORICAL_BASE_FIXTURE), separators=(",", ":")).encode()
)


@patch.object(REMOTE, "HISTORICAL_BASE_IDS_SHA256", HISTORICAL_BASE_FIXTURE_SHA256)
class ReleaseCohortTests(unittest.TestCase):
    """Pure catalog/source fixtures; no build, provider or package installation."""

    def catalog(self, version="0.1.6"):
        rows = [{"id": name, "available": True} for name in sorted(HISTORICAL_BASE_FIXTURE)]
        rows.append({"id": "custom-mcp", "available": True, "nativeKind": "custom_mcp"})
        if version in {"0.1.6", "0.1.7", "0.1.8"}:
            for identifier, (provider, tools) in REMOTE.SDK16_KEYLESS.items():
                rows.append({"id": identifier, "provider": provider, "auth": "none", "capability": "files",
                             "available": True, "agentTools": [], "readTools": sorted(tools)})
        if version in {"0.1.7", "0.1.8"}:
            for identifier, (provider, capability, prefix, reads, writes, _) in REMOTE.SDK17_OAUTH.items():
                rows.append({"id": identifier, "provider": provider, "auth": "oauth", "capability": capability,
                             "available": True, "readTools": sorted(prefix + op for op in reads),
                             "agentTools": sorted(prefix + op for op in writes)})
        if version == "0.1.8":
            for provider, (_, operations) in REMOTE.SDK18_GRAPH.items():
                rows.append({"id": provider, "provider": provider, "auth": "oauth", "capability": "files",
                             "available": True, "agentTools": [],
                             "readTools": sorted("files." + provider + "." + op for op in operations)})
            for identifier, (provider, capability, operations) in REMOTE.SDK18_MANUAL.items():
                rows.append({"id": identifier, "provider": provider, "auth": "token", "capability": capability,
                             "available": True, "agentTools": [], "readTools": list(operations),
                             "setupUrl": "https://example.com/docs", "setupInstructions": "Use your authorized token manually; live provider qualification is separate.",
                             "logoSvg": '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="#123ABC" d="M0 0Z"/></svg>'
                                        if provider in REMOTE.SDK18_BRANDMARK_PROVIDERS else ""})
        return rows

    def test_sdk17_binds_twenty_two_identities_and_exact_seven_nine_seven_operations(self):
        cohort = REMOTE.verify_catalog_cohort("0.1.7", self.catalog("0.1.7"))
        self.assertEqual(cohort["official_count"], 22)
        self.assertTrue(cohort["exact_version_cohort"])
        for identifier, count in (("google-calendar", 7), ("outlook-mail", 9), ("outlook-calendar", 7)):
            row = next(row for row in self.catalog("0.1.7") if row["id"] == identifier)
            self.assertEqual(len(row["readTools"]) + len(row["agentTools"]), count)

    def test_sdk17_rejects_substitution_auth_tool_duplicates_and_retains_keyless_guards(self):
        for identifier, field, value in (
                ("google-calendar", "id", "unreviewed-calendar"),
                ("google-calendar", "provider", "another-account-provider"),
                ("outlook-mail", "auth", "none"),
                ("outlook-mail", "capability", "files"),
                ("outlook-calendar", "available", False),
                ("outlook-calendar", "agentTools", ["files.outlook_calendar.raw"]),
                ("google-calendar", "readTools", ["files.google_calendar.events.get"] * 4),
                ("coingecko", "auth", "oauth")):
            with self.subTest(identifier=identifier, field=field):
                rows = self.catalog("0.1.7")
                next(row for row in rows if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.7", rows)

    def test_sdk17_source_fallback_must_match_all_new_entries(self):
        with tempfile.TemporaryDirectory(prefix="connector-source17-fixture-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            catalog = self.catalog("0.1.7")
            path.write_text(json.dumps({"version": "0.1.7", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.7", catalog)
            path.write_text(json.dumps({"version": "0.1.7", "connectors": self.catalog("0.1.6")}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback"):
                REMOTE.verify_source_python_catalog(root, "0.1.7", catalog)

    def test_sdk16_binds_nineteen_identities_and_one_custom_entry(self):
        cohort = REMOTE.verify_catalog_cohort("0.1.6", self.catalog())
        self.assertEqual(cohort["official_count"], 19)
        self.assertEqual(set(cohort["official_ids"]), HISTORICAL_BASE_FIXTURE | set(REMOTE.SDK16_KEYLESS))
        self.assertEqual(cohort["custom_ids"], ["custom-mcp"])
        self.assertTrue(cohort["exact_version_cohort"])

    def test_same_count_cannot_substitute_an_unreviewed_provider(self):
        rows = self.catalog()
        next(row for row in rows if row["id"] == "context7")["id"] = "context7-other"
        with self.assertRaisesRegex(ValueError, "identities differ"):
            REMOTE.verify_catalog_cohort("0.1.6", rows)

    def test_duplicate_or_misclassified_custom_identity_is_rejected(self):
        rows = self.catalog()
        rows.append(copy.deepcopy(rows[0]))
        with self.assertRaisesRegex(ValueError, "duplicate"):
            REMOTE.verify_catalog_cohort("0.1.6", rows)
        rows = self.catalog()
        next(row for row in rows if row["id"] == "custom-mcp")["nativeKind"] = "other"
        with self.assertRaisesRegex(ValueError, "custom MCP"):
            REMOTE.verify_catalog_cohort("0.1.6", rows)

    def test_new_keyless_contract_cannot_change_auth_scope_or_tools(self):
        for field, value in (("provider", "another-source"), ("auth", "oauth"),
                             ("capability", "ads"), ("available", False),
                             ("agentTools", ["files.coingecko.write"]),
                             ("readTools", ["files.coingecko.price", "files.coingecko.raw"]),
                             ("readTools", ["files.coingecko.price", "files.coingecko.price"])):
            with self.subTest(field=field, value=value):
                rows = self.catalog()
                next(row for row in rows if row["id"] == "coingecko")[field] = value
                with self.assertRaisesRegex(ValueError, "keyless connector contract"):
                    REMOTE.verify_catalog_cohort("0.1.6", rows)

    def test_historical_sdk15_keeps_its_exact_sixteen_identity_cohort(self):
        cohort = REMOTE.verify_catalog_cohort("0.1.5", self.catalog("0.1.5"))
        self.assertEqual(cohort["official_count"], 16)
        with self.assertRaisesRegex(ValueError, "identities differ"):
            REMOTE.verify_catalog_cohort("0.1.5", self.catalog())

    def test_older_content_bound_catalog_fixtures_remain_supported(self):
        cohort = REMOTE.verify_catalog_cohort("0.1.4", [
            {"id": "synthetic", "available": True},
            {"id": "custom-mcp", "nativeKind": "custom_mcp", "available": True}])
        self.assertFalse(cohort["exact_version_cohort"])
        self.assertEqual(cohort["official_count"], 1)

    def test_source_version_mismatch_is_rejected_before_any_build(self):
        with tempfile.TemporaryDirectory(prefix="connector-version-fixture-") as temporary:
            root = Path(temporary)
            go = root / "packages/connectors/catalog.go"
            python = root / "packages/connectors-python/pyproject.toml"
            go.parent.mkdir(parents=True)
            python.parent.mkdir(parents=True)
            go.write_text('const Version = "0.1.6"\n')
            python.write_text('version = "0.1.6"\n')
            self.assertEqual(REMOTE.source_sdk_version(root, "0.1.6"), "0.1.6")
            with self.assertRaisesRegex(ValueError, "source version differs"):
                REMOTE.source_sdk_version(root, "0.1.5")
            python.write_text('version = "0.1.5"\n')
            with self.assertRaisesRegex(ValueError, "source version differs"):
                REMOTE.source_sdk_version(root, "0.1.6")

    def test_sdk16_source_fallback_cannot_be_silently_repaired_by_build_snapshot(self):
        with tempfile.TemporaryDirectory(prefix="connector-source-catalog-fixture-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            catalog = self.catalog()
            path.write_text(json.dumps({"version": "0.1.6", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.6", catalog)
            stale = [row for row in catalog if row["id"] != "coingecko"]
            path.write_text(json.dumps({"version": "0.1.6", "connectors": stale}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback catalog differs"):
                REMOTE.verify_source_python_catalog(root, "0.1.6", catalog)
            path.unlink()
            # Historical SDK15 does not acquire this new source requirement.
            REMOTE.verify_source_python_catalog(root, "0.1.5", self.catalog("0.1.5"))


@patch.object(REMOTE, "HISTORICAL_BASE_IDS_SHA256", HISTORICAL_BASE_FIXTURE_SHA256)
class SDK18MetadataTests(unittest.TestCase):
    """Designed offline metadata fixtures; none attest live provider acceptance."""

    def catalog(self):
        return ReleaseCohortTests().catalog("0.1.8")

    def test_exact_114_official_plus_custom_and_180_manual_reads(self):
        receipt = REMOTE.verify_catalog_cohort("0.1.8", self.catalog())
        self.assertEqual(receipt["official_count"], 114)
        self.assertEqual(receipt["custom_ids"], ["custom-mcp"])
        self.assertEqual(sum(len(row[2]) for row in REMOTE.SDK18_MANUAL.values()), 180)
        self.assertEqual(sum(len(row[1]) for row in REMOTE.SDK18_GRAPH.values()), 12)
        self.assertEqual(len(REMOTE.SDK18_BRANDMARK_PROVIDERS), 45)

    def test_sdk19_patch_preserves_all_sdk18_catalog_and_source_guards(self):
        catalog = self.catalog()
        receipt = REMOTE.verify_catalog_cohort("0.1.9", catalog)
        self.assertTrue(receipt["exact_version_cohort"])
        self.assertEqual(receipt["official_count"], 114)
        self.assertEqual(receipt["official_ids"],
                         REMOTE.verify_catalog_cohort("0.1.8", catalog)["official_ids"])
        for identifier, field, value in (("coda", "auth", "oauth"),
                ("onedrive", "agentTools", ["files.onedrive.write"]),
                ("outlook-calendar", "readTools", ["files.outlook_calendar.raw"]),
                ("parallel-search", "auth", "token")):
            with self.subTest(identifier=identifier):
                changed = copy.deepcopy(catalog)
                next(row for row in changed if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.9", changed)
        with tempfile.TemporaryDirectory(prefix="connector-sdk19-source-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            path.write_text(json.dumps({"version": "0.1.9", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.9", catalog)
            path.write_text(json.dumps({"version": "0.1.8", "connectors": catalog}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback catalog differs"):
                REMOTE.verify_source_python_catalog(root, "0.1.9", catalog)

    def test_sdk_0_1_10_patch_preserves_all_sdk19_catalog_and_source_guards(self):
        catalog = self.catalog()
        receipt = REMOTE.verify_catalog_cohort("0.1.10", catalog)
        self.assertTrue(receipt["exact_version_cohort"])
        self.assertEqual(receipt["official_count"], 114)
        self.assertEqual(receipt["official_ids"],
                         REMOTE.verify_catalog_cohort("0.1.9", catalog)["official_ids"])
        for identifier, field, value in (("coda", "auth", "oauth"),
                ("onedrive", "agentTools", ["files.onedrive.write"]),
                ("outlook-calendar", "readTools", ["files.outlook_calendar.raw"]),
                ("parallel-search", "auth", "token")):
            with self.subTest(identifier=identifier):
                changed = copy.deepcopy(catalog)
                next(row for row in changed if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.10", changed)
        with tempfile.TemporaryDirectory(prefix="connector-sdk010-source-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            path.write_text(json.dumps({"version": "0.1.10", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.10", catalog)
            path.write_text(json.dumps({"version": "0.1.9", "connectors": catalog}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback catalog differs"):
                REMOTE.verify_source_python_catalog(root, "0.1.10", catalog)

    def test_sdk_0_1_11_patch_preserves_all_sdk010_catalog_and_source_guards(self):
        catalog = self.catalog()
        receipt = REMOTE.verify_catalog_cohort("0.1.11", catalog)
        self.assertTrue(receipt["exact_version_cohort"])
        self.assertEqual(receipt["official_count"], 114)
        self.assertEqual(receipt["official_ids"],
                         REMOTE.verify_catalog_cohort("0.1.10", catalog)["official_ids"])
        for identifier, field, value in (("coda", "auth", "oauth"),
                ("onedrive", "agentTools", ["files.onedrive.write"]),
                ("outlook-calendar", "readTools", ["files.outlook_calendar.raw"]),
                ("parallel-search", "auth", "token")):
            with self.subTest(identifier=identifier):
                changed = copy.deepcopy(catalog)
                next(row for row in changed if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.11", changed)
        with tempfile.TemporaryDirectory(prefix="connector-sdk011-source-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            path.write_text(json.dumps({"version": "0.1.11", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.11", catalog)
            path.write_text(json.dumps({"version": "0.1.10", "connectors": catalog}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback catalog differs"):
                REMOTE.verify_source_python_catalog(root, "0.1.11", catalog)

    def test_sdk_0_1_12_patch_preserves_all_sdk011_catalog_and_source_guards(self):
        catalog = self.catalog()
        receipt = REMOTE.verify_catalog_cohort("0.1.12", catalog)
        self.assertTrue(receipt["exact_version_cohort"])
        self.assertEqual(receipt["official_count"], 114)
        self.assertEqual(receipt["official_ids"],
                         REMOTE.verify_catalog_cohort("0.1.11", catalog)["official_ids"])
        for identifier, field, value in (("coda", "auth", "oauth"),
                ("onedrive", "agentTools", ["files.onedrive.write"]),
                ("outlook-calendar", "readTools", ["files.outlook_calendar.raw"]),
                ("parallel-search", "auth", "token")):
            with self.subTest(identifier=identifier):
                changed = copy.deepcopy(catalog)
                next(row for row in changed if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.12", changed)
        with tempfile.TemporaryDirectory(prefix="connector-sdk012-source-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            path.write_text(json.dumps({"version": "0.1.12", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.12", catalog)
            path.write_text(json.dumps({"version": "0.1.11", "connectors": catalog}))
            with self.assertRaisesRegex(ValueError, "Source Python fallback catalog differs"):
                REMOTE.verify_source_python_catalog(root, "0.1.12", catalog)

    def test_same_size_substitution_and_manual_write_or_oauth_promotion_rejected(self):
        for field, value in (("id", "not-reviewed"), ("provider", "another-tenant-provider"),
                ("auth", "oauth"), ("agentTools", ["files.coda.docs.write"]),
                ("readTools", ["files.coda.identity.get", "files.coda.raw"]), ("available", False)):
            with self.subTest(field=field):
                rows = self.catalog()
                next(row for row in rows if row["id"] == "coda")[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.8", rows)

    def test_unsafe_setup_and_fabricated_or_scripted_brandmarks_rejected(self):
        for identifier, field, value in (
                ("coda", "setupUrl", "http://example.com/docs"),
                ("coda", "setupUrl", "https://user:password@example.com/docs"),
                ("coda", "setupInstructions", ""),
                ("coda", "logoSvg", '<svg><script>run()</script></svg>'),
                ("airtable", "logoSvg", ""),
                ("airtable", "logoSvg", '<svg xmlns="http://www.w3.org/2000/svg"><use href="https://example.com/x"/></svg>'),
                ("airtable", "logoSvg", '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="#123ABC" d="M0 0Z"/></svg>\n')):
            with self.subTest(identifier=identifier, field=field):
                rows = self.catalog()
                next(row for row in rows if row["id"] == identifier)[field] = value
                with self.assertRaises(ValueError):
                    REMOTE.verify_catalog_cohort("0.1.8", rows)

    def graph_tools(self, provider="onedrive"):
        scope, operations = REMOTE.SDK18_GRAPH[provider]
        return [{"name": "files." + provider + "." + operation, "provider": provider,
                 "capability": "files", "risk": "read", "mode": "typed", "required_scopes": [scope],
                 "retry": {"max_attempts": 1}, "inputSchema": {"type": "object", "additionalProperties": False,
                 "properties": {}}}
                for operation in sorted(operations)]

    def test_graph_metadata_does_not_accept_caller_tenant_or_scope_widening(self):
        for provider, count in (("onedrive", 5), ("sharepoint", 7)):
            self.assertEqual(REMOTE.verify_sdk18_tools(provider, self.graph_tools(provider))["operations"], count)
        for field in ("connection_id", "provider", "drive_id", "site_id", "download_host", "bound_drive_id", "url", "headers", "access_token"):
            rows = self.graph_tools()
            rows[0]["inputSchema"]["properties"][field] = {"type": "string"}
            with self.assertRaisesRegex(ValueError, "host binding"):
                REMOTE.verify_sdk18_tools("onedrive", rows)
        for field, value in (("required_scopes", ["Files.ReadWrite.All"]), ("risk", "write"),
                             ("mode", "raw"), ("retry", {"max_attempts": 2})):
            rows = self.graph_tools()
            rows[0][field] = value
            with self.assertRaises(ValueError):
                REMOTE.verify_sdk18_tools("onedrive", rows)

    def definition_fixture(self):
        root = Path(__file__).resolve().parents[2]
        data = json.loads((root / "packages/connectors/definitions/batch02/providers.json").read_bytes())
        return copy.deepcopy(next(row for row in data["providers"] if row["catalog"]["Provider"] == "coda"))

    def manual_tools(self, definition):
        return [{"name": op["Name"], "provider": "coda", "capability": "files", "risk": "read", "mode": "typed",
                 "required_scopes": op.get("RequiredScopes", []), "retry": {"max_attempts": 1},
                 "inputSchema": REMOTE.reviewed_public_schema(definition, op)}
                for op in definition["manifest"]["Operations"]]

    def test_native_manual_schema_must_match_reviewed_source(self):
        definition = self.definition_fixture()
        rows = self.manual_tools(definition)
        self.assertEqual(REMOTE.verify_sdk18_tools("coda", rows, definition)["operations"], 2)
        missing_binding = self.manual_tools(definition)
        del missing_binding[0]["inputSchema"]["properties"]["connection_id"]
        with self.assertRaisesRegex(ValueError, "manual schema binding"):
            REMOTE.verify_sdk18_tools("coda", missing_binding, definition)
        wrong_provider = self.manual_tools(definition)
        wrong_provider[0]["inputSchema"]["properties"]["provider"] = {"enum": ["another-account-provider"]}
        with self.assertRaisesRegex(ValueError, "manual schema binding"):
            REMOTE.verify_sdk18_tools("coda", wrong_provider, definition)
        rows[0]["inputSchema"]["properties"]["url"] = {"type": "string"}
        with self.assertRaisesRegex(ValueError, "reviewed public schema"):
            REMOTE.verify_sdk18_tools("coda", rows, definition)
        rows = self.manual_tools(definition)
        rows[1]["inputSchema"]["required"].remove("doc_id")
        with self.assertRaisesRegex(ValueError, "reviewed public schema"):
            REMOTE.verify_sdk18_tools("coda", rows, definition)

    def test_manual_tokens_cannot_fabricate_oauth_scope_attestations(self):
        definition = self.definition_fixture()
        definition["manifest"]["Operations"][0]["RequiredScopes"] = ["vendor-documentation-permission"]
        rows = self.manual_tools(definition)
        rows[0]["required_scopes"] = []
        self.assertEqual(REMOTE.verify_sdk18_tools("coda", rows, definition)["operations"], 2)
        rows[0]["required_scopes"] = ["vendor-documentation-permission"]
        with self.assertRaisesRegex(ValueError, "schema/scope/risk/retry"):
            REMOTE.verify_sdk18_tools("coda", rows, definition)

    def test_cursor_only_exposes_bound_page_token_and_retains_resource_requirements(self):
        definition = self.definition_fixture()
        operation = definition["manifest"]["Operations"][1]
        operation["InputSchema"]["properties"]["cursor"] = {"type": "string", "maxLength": 8192}
        definition["operation_contracts"][operation["Name"]]["pagination"] = {
            "mode": "cursor", "request_arguments": ["cursor"], "response_fields": ["next"]}
        public = REMOTE.reviewed_public_schema(definition, operation)
        self.assertNotIn("cursor", public["properties"])
        self.assertEqual(public["properties"]["page_token"]["maxLength"], 16384)
        self.assertIn("doc_id", public["required"])
        self.assertIn("cursor", operation["InputSchema"]["properties"])
        operation["InputSchema"]["required"].append("cursor")
        with self.assertRaises(ValueError):
            REMOTE.reviewed_public_schema(definition, operation)

    def test_source_fallback18_cannot_omit_new_graph_or_manual_entries(self):
        with tempfile.TemporaryDirectory(prefix="connector-source18-fixture-") as temporary:
            root = Path(temporary)
            path = root / "packages/connectors-python/src/openagent_connectors/catalog.json"
            path.parent.mkdir(parents=True)
            catalog = self.catalog()
            path.write_text(json.dumps({"version": "0.1.8", "connectors": catalog}))
            REMOTE.verify_source_python_catalog(root, "0.1.8", catalog)
            catalog.pop()
            with self.assertRaisesRegex(ValueError, "Source Python fallback"):
                REMOTE.verify_source_python_catalog(root, "0.1.8", catalog)

    def test_source_setup_and_brandmark_bytes_bound_to_provenance(self):
        source = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory(prefix="connector-definitions18-fixture-") as temporary:
            root = Path(temporary)
            for relative in ["docs/brandmark-sources.json"] + [
                    "packages/connectors/definitions/" + batch + "/providers.json"
                    for batch in ("batch01", "batch02", "batch03")]:
                target = root / relative
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes((source / relative).read_bytes())
            marks = json.loads((root / "docs/brandmark-sources.json").read_bytes())
            for entry in marks["assets"]:
                target = root / entry["path"]
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes((source / entry["path"]).read_bytes())
            rows = self.catalog()
            by_id = {row["id"]: row for row in rows}
            for batch in ("batch01", "batch02", "batch03"):
                document = json.loads((root / ("packages/connectors/definitions/" + batch + "/providers.json")).read_bytes())
                for definition in document["providers"]:
                    row = by_id[definition["catalog"]["ID"]]
                    row["setupUrl"] = definition["authentication"]["primary_sources"][0]
                    row["setupInstructions"] = REMOTE.expected_setup_instructions(definition)
            for entry in marks["assets"]:
                row = next(row for row in rows if row.get("provider") == entry["provider"])
                row["logoSvg"] = (root / entry["path"]).read_text()
            definitions, receipt = REMOTE.verify_sdk18_definitions(root, rows)
            self.assertEqual(len(definitions), 90)
            self.assertEqual(receipt["brandmarks"], 45)
            by_id["coda"]["setupUrl"] = "https://example.com/not-the-reviewed-source"
            with self.assertRaisesRegex(ValueError, "reviewed source"):
                REMOTE.verify_sdk18_definitions(root, rows)
            by_id["coda"]["setupUrl"] = definitions["coda"]["authentication"]["primary_sources"][0]
            asset = root / marks["assets"][0]["path"]
            asset.write_bytes(asset.read_bytes() + b" ")
            with self.assertRaisesRegex(ValueError, "provenance"):
                REMOTE.verify_sdk18_definitions(root, rows)


if __name__ == "__main__":
    unittest.main()
