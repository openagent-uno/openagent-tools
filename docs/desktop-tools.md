# Desktop execution and live media

`@openagent/desktop-tools` is an optional engine-free TypeScript SDK. It owns
file/shell execution, owned native process lifecycle, scoped MCP/browser/native
bridges, provider catalog/resource validation and continuous desktop media.
Hosts inject verified process commands, principals and consent/grant policy.
Importing the SDK starts no process, enrolls no device and grants no access.

The canonical `sidecars/computer-control` binary supports three separate entry
points: ordinary MCP, `--desktop-stdio` (`openagent-desktop/1`) and
`--desktop-stream` (`openagent-video/1`). Input/capture use the same owning native
implementation. Desktop stdio is bounded NDJSON. The live protocol accepts
`display_id` (optional exact display), `fps` (1–30) and
`max_duration_seconds` (1–300). Explicit invalid/missing displays never fall back.
Stdin close/stop and host cancellation retire the owned encoder. Raw RGBA capture
feeds OpenH264 directly; it does not poll an MCP screenshot or write a recording.
Encoded dimensions are even; input dimensions retain canonical coordinate space.
Geometry change fails closed and requires reopening the view.

Video consists of one AVC Annex-B configuration followed by ordered key/delta
frames. The browser-only `/video` entry exposes `VideoCanvasDecoder`, checks codec
support and sequence/queue bounds, closes each decoded frame and resets only on
a new encoder configuration from the same source. Annex-B configuration and key
frame semantics follow the [W3C AVC registration](https://www.w3.org/TR/webcodecs-avc-codec-registration/).
No video is persisted. Permission or encoder errors are returned to the host.

Optional `/electron-video`, `/video-preload` and `/livekit-publisher` entries
compose an isolated sandboxed publisher and LiveKit track. The host supplies and
renews exact transport grants. Leases expire after 20 seconds, sender/frame and
URL are checked, and stop/expiry closes the owned processes/window/track. Encoder
cycles renew on the same source while the lease remains current. The root entry
does not import Electron or LiveKit; `/video` has no Node dependency.

Python `openagent_device_tools.media.NativeDesktopMedia` implements Core's
optional media executor contract without depending on Core. Hosts pass a trusted
command and call `qualify()` before advertising it. `stream_options` and
`video_packet` enforce the shared bounds. `native_desktop_command()` selects
only a packaged artifact qualified for the current platform and verifies its
SHA-256. It returns no command when that platform is absent.

## Desktop stdio requests

`hello` returns `protocol`, `version`, `platform` and `capabilities`. A host offers
an addition only when it is listed; a helper without the field predates them all.

| Capability | Meaning |
| --- | --- |
| `observe`, `act` | Actions with the arguments and results of `computer_observe` and `computer_act` ([contract](native-accessibility.md)), macOS only. Optional `scope` (at most 128 bytes) separates sessions. A picture arrives as `image: {mimeType, data, width, height}`. |
| `scroll_pixels` | `scroll` accepts `pixels` (1–10000). `amount` keeps meaning wheel steps, default 3, at most 100. |
| `drag_from` | `drag` accepts `fromX` and `fromY`; without them it starts at the pointer. |

A failed `observe` or `act` adds `code` and `sent` beside `error`; an `act` that
stopped at a step is a normal result with `ok: false`. The other input actions
use the shared pointer and keyboard and answer `route: "global_input"`,
`effect: "unverified"`.

`ComputerExecutor` sends one request at a time and queues up to 64 for at most
30 seconds. A cancelled or timed-out call ends only the helper: shells, files,
scoped tools and queued requests continue, and the next request starts a new
helper. `ComputerNativeError.outcome` is `unknown` when the action may have
happened; it is never sent again. `ComputerHelperError` carries the `code` and
`sent` of a refusal. The executor sets `scope` itself from the authenticated
context, whatever the caller passed. After a missing Screen Recording permission
the helper is replaced, because macOS shows a new grant only to a new process.

## Host helper startup

`HostProcessBridge` waits up to 60 seconds for the helper's `initialize` reply.
A frozen, signed helper may need operating-system signature checks and a cold
interpreter start; every later control request keeps the 10-second bound.
Hosts may pass `{ initializeTimeoutMs }` as the fourth constructor argument.
It must be finite, positive and at most 300000 (five minutes); other values
throw `RangeError` before any process starts. A helper that does not answer in
time fails with `host_tools_timeout` and is retired, never left serving.

## Artifacts and qualification

`packages/desktop-tools/native/manifest.json` is the canonical version/hash
inventory. Python and TypeScript distributions carry the same bytes and native
third-party notices. In the repository, run `npm run build:native` in
`packages/desktop-tools` on each target machine, then build/test/pack the SDK.
`nativeHelper` and `verifyNativeHelper` verify the complete bundle inventory,
including its application identity and signatures. They never compile a host-local
fork or accept old product helpers. Missing architectures fail explicitly.
Electron hosts must unpack `node_modules/@openagent/desktop-tools/native/**`
from ASAR and preserve the already signed native bundles during outer signing.

The manifest protocol is `openagent-native-artifacts/2`. Explicit control/view
roles select the same qualified native source. On macOS both roles retain the
established `com.openagent.computer-control` application bundle; control supports
macOS 12, while continuous ScreenCaptureKit media requires 12.3. Never extract the
Mach-O executable from its bundle: that loses the OS application identity and
breaks simultaneous MCP capture and live viewing. Rehash the full bundle with
`stage-native.cjs --refresh-manifest` after signing, notarization and stapling.

The release cohort is `@openagent/desktop-tools@0.1.0`, device tools `1.0.0b18`,
and native helper `0.1.7`. Public artifacts must carry all six qualified target
entries with immutable upstream source revisions. Windows builds statically link
the CRT; runtime discovery must not depend on a build machine’s installed
redistributable. Each target must pass an actual native protocol launch. Local qualification, signed release
artifacts and physical remote-device acceptance remain separate evidence.


## Desktop SDK 0.1.1

The desktop SDK allows up to 60 seconds for helper initialization by default.
The ordinary request timeout stays at 10 seconds. The initialization bound can
be configured up to five minutes. The native programs, their manifests and
their signatures are carried forward byte for byte from the qualified 0.1.0
package. This SDK update changes the TypeScript process bridge.
