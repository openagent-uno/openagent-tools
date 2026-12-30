from __future__ import annotations

import json
import os
import tomllib
from pathlib import Path

import pytest

from openagent_device_tools import (
    AGENT_IN_CHROME_MANIFEST,
    COMPUTER_CONTROL_MANIFEST,
    discover_sidecars,
    sidecar_source,
)
from openagent_device_tools._version import __version__


def test_device_guidance_preserves_target_and_background_policy() -> None:
    from openagent_device_tools.guidance import DEVICE_OPERATION_GUIDANCE as guidance

    for term in ("computers_execute", "same host", "generations", "taking focus", "background", "compact",
                 "dedicated profile", "unknown", "before retrying", "Never repeat a completed step"):
        assert term in guidance
    assert AGENT_IN_CHROME_MANIFEST.name in guidance
    for name in ("computer_observe", "computer_act"):
        tool = COMPUTER_CONTROL_MANIFEST.tool(name)
        assert tool.name in guidance
        assert {"pid", "window_id"} <= tool.input_schema["properties"].keys()


def test_device_tools_bundle_version_matches_package_release() -> None:
    project = Path(__file__).resolve().parents[1] / "packages/device-tools/pyproject.toml"
    assert __version__ == tomllib.loads(project.read_text(encoding="utf-8"))["project"]["version"]


def test_agent_in_chrome_sources_and_manifest_ship_with_device_tools() -> None:
    source = sidecar_source("agent-in-chrome")
    assert (source / "host" / "mcp-server.js").is_file()
    assert (source / "host" / "browser.js").is_file()
    assert (source / "tab-group-extension" / "manifest.json").is_file()
    assert AGENT_IN_CHROME_MANIFEST.name == "agent-in-chrome"
    assert {tool.name for tool in AGENT_IN_CHROME_MANIFEST.tools} >= {
        "tabs_context_mcp",
        "navigate",
        "read_page",
    }
    assert COMPUTER_CONTROL_MANIFEST.name == "computer-control"
    window_tools = {tool.name: tool for tool in COMPUTER_CONTROL_MANIFEST.tools}
    assert {"computer_list_displays", "computer_list_windows", "computer_capture_window"} <= window_tools.keys()
    assert window_tools["computer_list_displays"].classification.value == "read_only"
    assert window_tools["computer_list_windows"].classification.value == "read_only"
    assert window_tools["computer_capture_window"].classification.value == "read_only"
    assert set(window_tools["computer_capture_window"].input_schema["required"]) == {"window_id", "pid"}
    assert "display_id" in window_tools["computer"].input_schema["properties"]
    assert COMPUTER_CONTROL_MANIFEST.version == "0.2.1"
    assert (source / "host" / "browser-read.js").is_file()


def test_agent_in_chrome_lock_excludes_known_moderate_advisories() -> None:
    lock = json.loads(
        (sidecar_source("agent-in-chrome") / "host" / "package-lock.json").read_text()
    )
    packages = lock["packages"]
    assert packages["node_modules/@hono/node-server"]["version"] == "2.1.5"
    assert packages["node_modules/hono"]["version"] == "4.13.14"
    assert packages["node_modules/qs"]["version"] == "6.17.1"


def test_agent_in_chrome_discovery_honors_explicit_client_command(monkeypatch) -> None:
    command = ["/verified/node", "/verified/agent-in-chrome/mcp-server.js"]
    monkeypatch.setenv("OPENAGENT_AGENT_IN_CHROME_COMMAND", json.dumps(command))
    candidates = {candidate.name: candidate for candidate in discover_sidecars()}
    assert candidates["agent-in-chrome"].command == tuple(command)
    assert candidates["agent-in-chrome"].placeholder is AGENT_IN_CHROME_MANIFEST


def test_native_accessibility_tools_have_explicit_target_and_mutation_contracts():
    tools = {tool.name: tool for tool in COMPUTER_CONTROL_MANIFEST.tools}
    snapshot = tools["computer_accessibility_snapshot"]
    action = tools["computer_accessibility_action"]
    assert snapshot.classification.value == "read_only"
    assert action.classification.value == "mutating"
    assert set(snapshot.input_schema["required"]) == {"window_id", "pid"}
    assert set(action.input_schema["required"]) == {"snapshot_id", "element_id", "action"}
    assert action.input_schema["$defs"]["ElementAction"]["enum"] == ["press", "show_menu", "set_value"]
    assert "macOS only" in snapshot.description
    assert "automatically retried" in action.description
    assert "single-use" in snapshot.description
    assert (sidecar_source("computer-control") / "src" / "accessibility.rs").is_file()


def test_advanced_sidecar_catalog_preserves_argument_classification():
    browser = {tool.name: tool for tool in AGENT_IN_CHROME_MANIFEST.tools}
    assert AGENT_IN_CHROME_MANIFEST.version == "3.2.0"
    assert browser["browser_control"].classification_for({"action": "inventory"}).value == "read_only"
    assert browser["browser_control"].classification_for({"action": "request_takeover"}).value == "mutating"
    assert browser["browser_downloads"].classification_for({"action": "read"}).value == "read_only"
    source = sidecar_source("agent-in-chrome") / "host"
    assert (source / "browser-advanced.js").is_file()
    assert (source / "browser-advanced-tools.json").is_file()
    lock = json.loads((source / "package-lock.json").read_text())["packages"]
    for name, version in {"@modelcontextprotocol/sdk": "1.32.2", "ws": "8.22.0", "zod": "4.6.7", "playwright-core": "1.62.1"}.items():
        assert lock["node_modules/" + name]["version"] == version


def test_every_module_of_the_browser_sidecar_is_packaged():
    """A module left out of the wheel stops the installed sidecar from starting."""
    host = sidecar_source("agent-in-chrome") / "host"
    root = Path(__file__).resolve().parents[1]
    included = (root / "packages/device-tools/pyproject.toml").read_text()
    for module in sorted(path for path in host.glob("*.js")):
        assert f'agent-in-chrome/host/{module.name}" =' in included, module.name


def test_advanced_native_catalog_is_explicit_and_ships_sources():
    tools = {tool.name: tool for tool in COMPUTER_CONTROL_MANIFEST.tools}
    assert {"computer_list_apps", "computer_launch_app", "computer_app_policy", "computer_window_input", "computer_select_text", "computer_perform_action", "computer_paste", "computer_audio_start", "computer_audio_stop"} <= tools.keys()
    assert tools["computer_list_apps"].classification.value == "read_only"
    assert tools["computer_app_policy"].classification.value == "read_only"
    for name in ["computer_window_input", "computer_paste", "computer_select_text", "computer_perform_action"]:
        assert "snapshot_id" in tools[name].input_schema["required"]
        assert tools[name].classification.value == "mutating"
    assert "source" in tools["computer_audio_start"].input_schema["required"]
    assert "all_system_output" in tools["computer_audio_start"].input_schema["properties"]
    source = sidecar_source("computer-control")
    assert (source / "build.rs").is_file()
    assert (source / "src" / "advanced.rs").is_file()
    assert (source / "src" / "native_advanced.m").is_file()


def test_every_native_source_file_ships_in_the_wheel() -> None:
    """The wheel lists files by name: a missing one breaks a build from it."""
    root = Path(__file__).resolve().parents[1]
    project = tomllib.loads((root / "packages/device-tools/pyproject.toml").read_text(encoding="utf-8"))
    shipped = project["tool"]["hatch"]["build"]["targets"]["wheel"]["force-include"]
    for source in (root / "sidecars/computer-control/src").iterdir():
        assert f"../../sidecars/computer-control/src/{source.name}" in shipped, source.name


def test_one_window_can_be_read_and_operated_through_declared_tools() -> None:
    from openagent_device_tools.sidecars import FALLBACK_MANIFESTS

    for manifest in (COMPUTER_CONTROL_MANIFEST, FALLBACK_MANIFESTS[0]):
        observe, act = manifest.tool("computer_observe"), manifest.tool("computer_act")
        assert observe.classification.value == "read_only"
        assert act.classification.value == "mutating"
        assert set(act.input_schema["required"]) == {"window_id", "steps"}
        assert "required" not in observe.input_schema or not observe.input_schema["required"]
        for tool in (observe, act):
            assert "macOS only" in tool.description


def test_recorded_catalog_matches_the_complete_materialized_contract():
    from openagent_device_tools import sidecars
    from openagent_tool_protocol.manifests import contract_payload

    recorded = json.loads(Path(sidecars.__file__).with_name("sidecar-manifests.json").read_text())
    for manifest in (COMPUTER_CONTROL_MANIFEST, AGENT_IN_CHROME_MANIFEST):
        # Includes policy discriminators: an incomplete raw capture must not
        # silently depend on fallback fields added only at import time.
        assert recorded[manifest.name] == contract_payload(manifest)


def test_fallback_manifests_never_declare_less_effect_than_the_recorded_catalog():
    """A host may admit a principal to read-only tools by these declarations."""
    from openagent_device_tools.sidecars import FALLBACK_MANIFESTS

    risk = {"read_only": 0, "idempotent": 1, "mutating": 2}
    recorded = {manifest.name: manifest for manifest in (COMPUTER_CONTROL_MANIFEST, AGENT_IN_CHROME_MANIFEST)}
    compared = 0
    for fallback in FALLBACK_MANIFESTS:
        for tool in fallback.tools:
            authoritative = recorded[fallback.name].tool(tool.name)
            if authoritative is None:
                continue
            probes = [{}]
            for rules in (tool.classification_by_argument, authoritative.classification_by_argument):
                probes += [{argument: value} for argument, values in rules.items() for value in values]
            for arguments in probes:
                declared = risk[tool.classification_for(arguments).value]
                assert declared >= risk[authoritative.classification_for(arguments).value], (tool.name, arguments)
                compared += 1
    assert compared > 20
    browser = {tool.name: tool for tool in FALLBACK_MANIFESTS[1].tools}
    # Each of these changes browser state for some argument, so none is a proven read.
    for name in ("tabs_context_mcp", "read_console_messages", "read_network_requests"):
        assert browser[name].classification.value == "mutating"
    desktop = {tool.name: tool for tool in FALLBACK_MANIFESTS[0].tools}["computer"]
    assert desktop.classification_for({"action": "get_screenshot"}).value == "read_only"
    assert desktop.classification_for({"action": "type"}).value == "mutating"
    assert desktop.classification_for({}).value == "mutating"


@pytest.mark.asyncio
@pytest.mark.parametrize("name", ["computer-control", "agent-in-chrome"])
async def test_actual_mcp_sdk_catalog_matches_advertised_snapshot_exactly(name):
    """Optional release fixture: initialize/list only; never launch/control a UI."""
    value = os.environ.get("OPENAGENT_DEVICE_TOOLS_PROBE_BUNDLE")
    if not value:
        pytest.skip("Set OPENAGENT_DEVICE_TOOLS_PROBE_BUNDLE to an owned built bundle")
    from openagent_capability_host.config import PluginSpec
    from openagent_capability_host.mcp_stdio import MCPStdioServer
    from openagent_tool_protocol.manifests import contract_payload

    bundle = Path(value).resolve()
    if name == "computer-control":
        filename = "openagent-computer-control.exe" if os.name == "nt" else "openagent-computer-control"
        binary = bundle / filename
        app_binary = bundle / "openagent-computer-control.app/Contents/MacOS/openagent-computer-control"
        if app_binary.is_file():
            binary = app_binary
        command = (str(binary),)
        expected = COMPUTER_CONTROL_MANIFEST
    else:
        command = (str(bundle / ("node.exe" if os.name == "nt" else "node")),
            str(bundle / "agent-in-chrome/host/mcp-server.js"))
        expected = AGENT_IN_CHROME_MANIFEST
    assert all(Path(part).is_file() for part in command), "The explicitly selected fixture is incomplete"
    adapter = MCPStdioServer(PluginSpec(name, command), placeholder=expected)
    try:
        await adapter.start()
        assert adapter.raw_initialize["serverInfo"] == {"name": expected.name, "version": expected.version}
        assert adapter.raw_initialize["instructions"] == expected.instructions
        # No dropping additionalProperties, number bounds, uniqueItems, refs,
        # discriminators or metadata merely to make a stale snapshot pass.
        assert contract_payload(adapter.manifest) == contract_payload(expected)
    finally:
        await adapter.close()


def test_browser_observations_keep_action_effects_and_exact_targets():
    from openagent_device_tools.sidecars import FALLBACK_MANIFESTS

    for manifest in (AGENT_IN_CHROME_MANIFEST, FALLBACK_MANIFESTS[1]):
        for name in ("navigate", "computer", "form_input"):
            tool = manifest.tool(name)
            assert tool.classification_for({"observe": "compact"}).value == "mutating"
            assert "tabId" in tool.input_schema["required"]
            assert "observe" not in tool.input_schema["required"]
            assert "compact" in str(tool.input_schema["properties"]["observe"])
        assert manifest.tool("read_page").classification_for({"filter": "compact"}).value == "read_only"
    assert "compact" in AGENT_IN_CHROME_MANIFEST.tool("read_page").input_schema["properties"]["filter"]["enum"]
