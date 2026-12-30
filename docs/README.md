# Independent OpenAgent tools

- [Shared Web v1](../packages/web-search/docs/service.md) covers search, public content, browser sessions, operator controls and client adapters.

- [Browser lifecycle and permission verification](browser-reference-reliability.md)
  covers exact supervised endpoint recovery, tab handle retirement and
  context-bound revocation in device-tools b20.

- [Bounded model-free DOM reads](browser-read.md) — device-tools b19 source contract,
  explicit URLs/selectors, existing profile ownership and stop conditions.

- [Operation-scoped MCP client and typed errors](../packages/mcp-client/README.md)
  covers cancellation, bounded catalogs and the private host process
  contract for individually admitted reads.

- [Independent MCP stdio server starter](../examples/mcp-server/README.md) — installable example and real stdio contract test.

## Architecture and use

- [Agnostic architecture: mandatory in every OpenAgent repository](AGNOSTICISM.md)
- [Component responsibilities, organization and communication](COMPONENTS.md)
- [Using the kernel, clients, tools and runners](USAGE.md)


- [One window in the background, native accessibility snapshots and actions](native-accessibility.md) — `computer_observe` and `computer_act` are a source candidate checked on an owned window only; device-tools `1.0.0b5` / computer-control `0.1.4` source candidate; actual owned AppKit acceptance, signed product adoption still separate.

- [Native X11 typing: published Linux x64 component0.1.3 and native regression](native-x11-typing.md)
- [Gmail central technical qualification](central-gmail-qualification-2026-10-22.md) — seven-operation composite evidence, corrected attachment limits and Google review still pending; general availability remains disabled.

The [ChatGPT app inventory and connector coverage](chatgpt-app-coverage.md)
records all publicly observed category cards, the editorial Popular order and
the API/MCP research backlog. Implementation, registration, published artifacts
and real provider qualification are recorded separately.

The [published shared SDK/runner **0.1.8**](https://github.com/openagent-uno/openagent-tools/releases/tag/connectors-v0.1.8)
contains **114 official entries plus Custom MCP**, **315 read tools** and **82
actions**. Its [publication/qualification receipt](connector-sdk-0.1.8-qualification.json)
binds source, manifest, 11 verified public assets and actual Linux-native checks.
The new cohort comprises 90 manual-credential profiles with two typed reads each,
and OneDrive/SharePoint with 12 reads. These are limited API subsets, not full
ChatGPT app parity, new common OAuth registrations or new live-provider QA.

OpenAgent Server/CLI **44** and App **21** remain public on SDK **0.1.7**.
The [coverage index](chatgpt-app-coverage.md) separates SDK publication from
receiving-product adoption and provider acceptance. The historical
[0.1.7 contract](connector-calendar-mail-0.1.7-candidate.md) and
[qualification receipt](connector-calendar-mail-0.1.7-qualification.json) remain
unchanged. Real Google/Microsoft consent and common enrollment remain separate
gates; no provider is activated by this SDK release.

The public capability guide is at
[openagent.uno](https://openagent.uno/guide/mcp); this repository remains the
canonical source for package contracts, provenance and verification evidence.

Each package can run as an MCP server or be called as a Python capability without
installing the agent engine. Filesystem, editor and shell import only the neutral
`openagent-tool-protocol`; native sidecars are owned here. The optional generic
`openagent-capability-host` is owned by core and depends on the neutral protocol;
the protocol has no dependency on that host or engine. The standalone product
composes these packages through its `openagent-host-tools` compatibility facade.

See [extraction provenance](provenance.json). MCP names and result envelopes,
shell completion events, sidecar sources and signing identifiers are preserved.

The shell server's optional `activity()` reports its running background shells
(`{"kept": n, "kind": "background_shell"}`). A capability host that stops idle
machines reads it through `CapabilityHost.activity()` and keeps a machine
running while any of them is alive, so work started with
`run_in_background=True` is not interrupted by an idle release.

See [verification](verification.md) for package installation checks and the
explicit limits of native/platform qualification. Build wheels with
`python packaging/build.py --out /absolute/artifact-directory`.

Device-tools `1.0.0b2` adds `computer_list_windows` and
`computer_capture_window` to the local computer-control sidecar. The first
returns current window ID, process ID, app/title, bounds and focus state; the
second re-resolves that exact ID/process pair and returns a downsampled PNG or
a stale-target error. They require the same verified client registration and
OS screen-capture permission as the existing computer tool. The b2 package does not provide an accessibility tree or element-targeted native actions.
The [b5 source candidate](native-accessibility.md) adds bounded macOS native AX
snapshots and single-use element actions with explicit platform and permission
errors; its publication and product adoption remain separate.
Device-tools `1.0.0b3` also adds `computer_list_displays`. The `computer` tool
accepts an exact `display_id` for pointer coordinates, cursor position and
screenshots; call `computer_list_displays` first. Coordinates are relative to
that display and changed or undiscovered IDs fail.
Keyboard focus and screen recording cannot be bound to a display, so the tool
rejects `display_id` for those actions. The default remains the primary display.

`openagent-execution` supplies process execution when a host explicitly enables
code execution. It depends on `openagent-shell`, not the core. The core defines
its structural `CodeExecutor` protocol and accepts an instance from the product.

Filesystem manifest 1.0.1 and Editor manifest 1.1.0 name the registered
destination accurately in both client and server composition. Editor also adds
`apply_patch`: unified-diff hunks against one
existing UTF-8 file, with every context line checked before an atomic replace.
Shell manifest 1.1.0 adds read-only `shell_processes` with optional PID/name
filters and a bounded result. It omits process arguments and environment values.
Both tools travel through the existing editor/shell registrations, so an App or
CLI connection exposes the verified local destination and the standalone server
exposes only its own configured workspace destination.
No package chooses local, Docker or SSH from process-global environment variables.
The host supplies environment, interpreter, transport and isolation policy and
closes the instance it owns. Remote PTC requires an explicit filesystem bridge;
SSH process support alone does not enable PTC over SSH.

`@openagent-uno/meta-ads-mcp-server` is an independently runnable MCP server,
derived from the MIT-licensed `hashcott/meta-ads-mcp-server` 1.5.1. It preserves
the upstream catalog and adds `meta_ads_upload_ad_video`. Public Google Drive
sharing links are converted to direct downloads before Meta fetches the video.
The tool remains gated by `META_ADS_ENABLE_WRITE_TOOLS=true`; installing the
archive does not register it in a runtime.

Use a dedicated empty output directory for tool artifacts. A product image must
select the required tool wheels explicitly and obtain `openagent-core`, modules,
capability-host and standalone composition packages from their own release
manifests. Do not mix earlier integration wheelhouses that contain packages with
the same beta version but different builds.

The stable Python runtime set `v1.0.0` pairs Shell and Execution `1.0.0`.
Install the exact pair from the same manifest. A host that releases idle
machines should start a background command in a disposable directory and
check `CapabilityHost.activity()` on the installed packages. The report
must remain busy after the call returns and clear when the process exits.
A shell package without activity reporting is unsuitable for idle release.
The protocol, editor and filesystem wheels retain their previous bytes.
Device and connector packages follow their own release schedules.

Tools beta 10 publishes shell `1.0.0b6` and execution `1.0.0b6`. The shell
server reports its running background shells through `activity()`, so a host
that releases idle machines keeps one running while such a shell is alive.
Execution changes only its exact shell requirement. The other wheels are reused
byte for byte from Tools beta 9.

Tools beta 9 publishes filesystem `1.0.0b4`. Filesystem reads and attachments
bound the bytes read from one open regular file and report a distinct macOS
permission error. Device Tools beta 21 adds attachment delivery for downloads
managed by the active browser session and includes the browser transport and
permission fixes from beta 20.

For this migration, the qualified independent Python wheel set is recorded in
`../.migration/openagent-v1/artifacts/tools-final-2/manifest.json` relative to this
repository. It contains exactly six wheels (protocol, filesystem, editor, shell,
device-tools and execution), with SHA-256, byte size and the implementation commit
`c348e6c` (editor workspace bounds); five unchanged wheels retain the hashes
from `tools-final`. Earlier `artifacts/tools` files remain diagnostic evidence and include
obsolete core/product builds; they are not a release wheelhouse. The separate web
search archive remains in the earlier evidence directory with its own package
version and verification results.

Release `v1.0.0-beta.2` adds the independently installable Meta Ads archive.
Its manifest covers the six Python wheels and both npm archives from the same
source snapshot.

The `v1.0.0-beta.3` release has filesystem, editor and
shell wheels at `1.0.0b2`, device-tools at `1.0.0b3`, and execution at
`1.0.0b2` so it depends on the same shell version as host-tools. The neutral
protocol remains at its existing pinned version.

Device-tools `1.0.0b4` lets an explicitly registered server-host browser
identify itself in MCP instructions and disconnect from an independently
supervised Chrome without closing that Chrome process. App and CLI behavior
remains unchanged.

The shell and execution `1.0.0b5` packages support an explicitly enrolled Linux
task guest. Human clients can reconnect to its terminal and read its registered
preview endpoint. See the [guest setup and capability contract](USAGE.md#direct-terminal-and-preview-on-a-task-computer).

Release `v1.0.0-beta.7` publishes shell `1.0.0b4` and execution `1.0.0b4`
(which depends on that shell). A shell server started without an explicit
environment on macOS resolves `PATH` from the user's login shell, so a GUI
App host finds the same programs as the user's terminal; `shell_exec` refuses
sub-second timeouts with an error naming the millisecond unit instead of
terminating the command after a few milliseconds. The other wheels are reused
byte for byte from `v1.0.0-beta.6`.

- [Calendar and mail 0.1.7 prerelease](connector-calendar-mail-0.1.7-candidate.md) — operation subsets and remaining acceptance gates.

- [Browser reference, form and transport reliability — source qualification, 30 October 2026](browser-reference-reliability.md).

- [Browser launch, pipe transport and explicit host confinement adapters](browser-launch.md) — device-tools b9 source contract.

- [Desktop execution, live media and native artifacts](desktop-tools.md)
