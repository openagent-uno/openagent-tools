# Extraction verification

The migration retains the full `openagent-host-tools` history and imports the
web-search path history without squashing it. Tags are namespaced under
`legacy/host-tools/`. [provenance.json](provenance.json) records the source commits.

Verified on macOS arm64 with Python 3.12 and Node 22:

| Check | Result |
| --- | --- |
| Existing product host-tools suite against extracted implementations | 87 passed; 2 skipped |
| Explicit generic capability host, ownership and overlapping keys | 4 passed |
| Independent Python tool and official MCP stdio clients | 6 passed; 1 Windows-only skip |
| Noneditable wheel installation outside all repositories | 35 passed; 1 Windows-only skip |
| Web-search build and search-engine regression | 2 passed |
| Meta Ads video URL normalization and MCP discovery | 6 tests; 55-tool write-enabled handshake |
| Native computer-control tests (`cargo test --locked`) | 37 passed; 2 real-display tests intentionally ignored |

The noneditable installation contains `openagent-capability-host`, the neutral
protocol, concrete tools and the standalone compatibility facade, all at
`1.0.0b1`. Module paths were checked to resolve inside its `site-packages`, not to
an editable checkout. Filesystem, editor and shell were started as independent
MCP stdio subprocesses using the official MCP client. Two shell instances receive
separate environment snapshots. Reusing a principal and idempotency key in two
capability hosts does not share state; closing one leaves the other functional.

`packaging/build.py --out DIR` builds six Python tool wheels plus the web-search
and Meta Ads npm archives from one temporary source snapshot. It rejects a
nonempty output directory and writes `manifest.json` with the exact commit,
dirty flag, source digest and SHA-256/size of every artifact. Native source inclusion uses an explicit file list so generated
`target`, `node_modules` and `__pycache__` trees cannot enter the device wheel.
The product owns host-tools installers, signing and updater scripts; they consume
native sources through the installed device package's `sidecar_source()` API.

No production data or old source checkout was modified. No package was published,
and signed cross-platform bundles, updater chains, real display capture/control,
and provider-backed web search have not been qualified by these checks. The
inherited web-search lockfile reports 10 npm audit findings (1 low, 3 moderate,
6 high); no dependency upgrade was mixed into this source-preserving extraction.

The independent `openagent-execution` wheel adds explicit local/Docker/SSH process
backends without global factories or engine imports. Three installed-wheel tests
exercise independent environment snapshots, real cancellation preventing a later
filesystem effect, and rejection of unsupported remote RPC routing. Five core
interop tests execute real Python through Unix and file RPC, verifying opaque
tool references, full results, current authorization, dry-run, call budgets,
missing-executor/isolation refusal, timeout and per-run cleanup. File transport
was qualified using a local fixture, not a running Docker container. Real Docker
and SSH execution and native Windows process behavior remain unqualified.

## Native capability expansion (unreleased source)

Filesystem, editor and shell wheels `1.0.0b2` correct destination instructions
and add `apply_patch` and `shell_processes`.
The editor refuses stale unified-diff context and paths outside configured
roots; the process reader returns only PID and executable name. On macOS arm64,
the repository suite passed with 23 tests and one Windows-only skip. Installed
wheel MCP stdio clients called both new tools from a temporary directory
outside every repository. A separately installed standalone capability-host
wheel discovered and called both tools, then rejected a new process call after
consent revocation. Product host-tools source tests passed with the updated
manifest lock. Signed native bundles, Windows/Linux process listing and a
deployed App/CLI/server remain to be qualified for this version.

Device-tools `1.0.0b2` adds two read-only window tools to the local
computer-control sidecar. On macOS arm64, the `0.1.1` binary passed 37 Rust
tests (two real-display tests ignored). An MCP stdio client discovered the
three computer tools, listed 29 live windows and captured a focused window as
PNG without printing its pixels. Standalone host-tools composition discovered
and called `computer_list_windows`, then removed the tool and denied further
calls after consent revocation. The repository Python suite passed 23 tests
with one Windows-only skip. These observations establish this Mac's path only;
signed App bundles and Windows/Linux desktop behavior remain separate gates.

Device-tools `1.0.0b3` adds display discovery and explicit display targeting
for screenshots and pointer actions. The native Rust suite passed 38 tests
(two real-display tests ignored). An MCP stdio client listed the Mac's display,
captured it with its exact ID, and confirmed a stale ID fails without falling
back to another screen. Undiscovered IDs and clicks without coordinates on an
explicit display were rejected. Coordinate mapping with a negative display origin is
unit-tested. A real multiple-monitor setup and signed cross-platform bundles
remain unqualified.

## Device location candidate

The 0.1.0 beta 1 package has three Python checks and four JavaScript
checks using synthetic readings. They cover scope and argument rejection,
denial, malformed and stale inputs, precision, timeout, cancellation,
single-use challenges, duplicate calls and untrusted nearby place data.
Run the [package tests](../packages/device-location/README.md) with the
candidate wheel on PYTHONPATH. The Python wheel can be reproduced with
SOURCE_DATE_EPOCH=1797033600, umask 022 and Python 3.11 using pip wheel
with --no-build-isolation and --no-deps. No device, live location request
or provider credential is needed for these checks.
