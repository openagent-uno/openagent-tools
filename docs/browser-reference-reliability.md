# Browser reference and transport reliability

## Agent view rewrite, 29 December 2026 (source, not published)

The [sidecar guide](../sidecars/agent-in-chrome/README.md#compact-observations)
owns the current contract. The sections below describe earlier versions. What
they say about field values, hidden tabs, `observe` and frames is superseded.

| Area | Before | Now |
| --- | --- | --- |
| Keys | Named keys had no key code or text and no native effect | Complete events; Enter submits, Backspace deletes, arrows move |
| Dialogs | A `confirm` blocked every call until a 30 s timeout, unreported | Reported by the action that opened it, answered only by `browser_dialog` |
| Background tabs | Hover took about 5 s, wheel input timed out, timers ran at 2 per second | Same speed as a visible tab, without activation |
| After an action | One look after about 50 ms | Bounded settle check, then only what changed |
| Refs | 40 characters each | 5 to 8 characters, bound to one document of one tab |
| Frames | Invisible to the basic tools | Read and used in place, other sites and closed shadow roots included |
| Limits | Depth 15 and character caps, partly silent | Every cut is counted and says how to continue |

One local page (60 orders, 27 links, viewport 1280x800), same fixture for both versions:

| Result | Before | Now |
| --- | --- | --- |
| Compact view | 3,955 characters, cut, 60 refs (2,331 characters), no page text | 3,184 characters, complete, 75 refs (441 characters), page text included |
| Click | 24-character receipt, or 3,989 with a view | 104 characters: receipt and what changed |
| Scroll by 500 px | 109 KB JPEG (base64) | 3,055 characters |

An action now takes about 0.2 to 0.4 s on that page because it waits for the page
to settle; it took under 0.1 s before.

Every new behaviour test was also run against the previous source and failed
there, with one difference to note: stale and other-tab refs were already
refused, and only the error codes are new.

Result on macOS ARM64 with headless Chromium 150: **79 host tests passed, 0 failed,
0 skipped** (two runs of `node --test --test-concurrency=2` over all 16 files). The
23 behaviour tests also passed with the standalone `chrome-headless-shell`. The
settle test was repeated 48 times, eight at a time on a loaded machine, without a
failure. Linux, Windows, headed windows and installed products were not run.

## Compact observations in device-tools `1.0.0b26`

The [sidecar guide](../sidecars/agent-in-chrome/README.md#compact-observations)
describes the optional snapshot and action parameters. Clients discover
support in the tool schema. Existing read modes and explicit pixel capture
remain available. Compact views omit field values, link targets and image
sources. Visible text can still contain private data. Input receipts omit
typed text and password fields omit their values in all tree modes.

Navigation observes the committed main document once its DOM is ready.
History and fragment moves can finish without a load event. Observation
after dispatch has a separate two-second deadline. It only retries reads
during a document transition. An unavailable observation leaves the dispatch
receipt intact. A hover that moves or replaces a referenced target cancels
the click before the press. A hidden tab takes direct pointer input and
scrolls via its DOM without activating a different tab.

Run `node --test browser-reliability.test.mjs` in the sidecar host with its
locked dependencies and a Chromium binary. The isolated browser fixture
checks background focus, one click despite a failed observation, changed
targets, stale refs, hidden fields, hash/history transitions and a page
whose image never finishes. It reports snapshot bytes on 500 links and
elapsed time for a click, count read and scroll. These are local fixture
measurements, not a site latency guarantee.

## Earlier reliability work

Device-tools `1.0.0b20` packages the supervised-profile and stale-tab fixes
along with [context-bound permission revocation](browser-advanced.md#human-control-and-permissions).
The installed wheel's browser code is qualified on Linux with an isolated
persistent Chromium profile and signed fixture permissions. Beta publication
is a component release. A receiving host selects the exact wheel when
rebuilding its distribution.

Unreleased source work, 30 October 2026. This is a behavioral comparison against
local client code, not a claim of complete Codex/browser-service parity.

The inspected local Codex browser client is
`/Applications/ChatGPT.app/Contents/Resources/cua_node/lib/node_modules/@oai/browser-desktop/scripts/browser-client.mjs`.
It exposes tab-scoped browser operations and distinguishes locator failure cases
such as `multiple_matches`, `intercepted` and `no_visible_match`. It also contains
API/transport boundaries for frame targeting and credential recovery. Those
client boundaries do not provide the implementation of its remote browser
service. No proprietary implementation was copied into OpenAgent.

## Gaps and source changes

| Area | Observed OpenAgent gap | Implemented behavior |
| --- | --- | --- |
| Element identity | Every document/tab restarted the same `ref_1` counter, allowing an old or other-tab ref to select a different element | Random document-scoped refs; current-document/connected-node checks; prototype-like strings cannot access inherited objects |
| Element lifetime | A detached or adopted DOM node could still resolve through its WeakRef | Reject disconnected nodes and nodes moved into another frame/document |
| Pointer target | Ref coordinates could point behind an overlay or to a disabled element | Scroll current element into view, validate dimensions and effective disabled state, hit-test through open shadow roots and reject interception |
| Form target | A container silently selected the first nested input, non-fields accepted invented `.value` properties, and unknown select values reported success | Require one editable target, reject ambiguous/disabled/read-only/unsupported targets and missing/ambiguous/disabled select options; boolean checkbox/radio validation |
| Discovery | Matching ancestor containers could fill all 20 results before the actionable control | Rank interactive and exact-name matches before matching containers while retaining the bounded output; reject blank queries |
| Browser/session lifetime | Concurrent calls could attach the same target repeatedly; retired connection/session listeners could affect current state | One pending attachment per target; exact connection/session checks, detach disposal, and old-connection close isolation |
| CDP responses | Session identity was not checked; close left calls and event waits pending | Bind replies to the requested session, reject only detached-session work, settle owned waiters on close, clean up timeout/abort listeners |
| Cancellation | MCP cancellation was not passed to browser commands or waits | Per-invocation AbortSignal propagation; ignore late responses without replay; attempt key/mouse release after interrupted input sequences |
| Result accuracy | Invalid refs and failed navigation/viewport operations could report successful tool results; zero-duration waits became one second | Explicit ref/navigation/viewport failures, positive integer tab IDs and bounded dimensions/counts, explicit zero-duration waits |
| Screenshot identity | Timestamp-based IDs could collide during concurrent captures | Random unique screenshot IDs retain exact captured bytes |

The tool names and existing persistent browser/profile identity remain unchanged.
The independently supervised-browser shutdown rule remains in place. New refs
are opaque strings and must be acquired through `find`/`read_page` in the current
document. They are not persistent selectors and cannot be imported from another
tab or a restored document.

Browser tab IDs remain positive integers and are opaque to callers. A new MCP
controller assigns IDs from a fresh range even when the supervised browser and
its profile stay open. If a tab tool returns `tab_not_found`, list the current
tabs before starting a new operation. An existing controller can reconnect to
the same exact Chromium target without carrying IDs into another profile.
An external profile whose verified endpoint is unavailable returns
`configured_browser_unavailable`; a browser on the same port does not
authorize attachment by itself.

Cancellation stops local waiting and subsequent dispatched work; CDP cannot undo
an operation already accepted by Chrome. No mutation is automatically retried.
Pointer/key release is cleanup against the same still-attached session, not a
fallback to another browser or tab. Arbitrary JavaScript, browser navigation and
coordinate actions retain their existing explicit capability/consent boundary.

## Verification

Command from the repository root:

```console
node --test sidecars/agent-in-chrome/host/browser-reliability.test.mjs sidecars/agent-in-chrome/host/browser-external.test.mjs
```

Result on this Mac: **11 passed, 0 failed, 0 skipped**, 8.59 seconds. Five tests
use a loopback WebSocket fixture for close, reply/session binding, cancellation
and late responses, detached sessions and timeout/event cleanup. Five tests run
the installed Google Chrome in isolated temporary headless profiles: tab and
new-document refs, adopted iframe nodes, form ambiguity/validation, actionable
find ranking, actual MCP stdio cancellation and stale-ref errors, interception
and disabled targets. The existing external-browser shutdown regression is
included. The fixture owns only its temporary profiles/processes and does not
attach to a user's normal browser profile.

`node --check` passed for `cdp.js`, `page-script.js` and `mcp-server.js`;
`git diff --check -- sidecars/agent-in-chrome/host` passed.

Tests discover an installed Chromium binary (or
`OPENAGENT_TEST_CHROME_BINARY`). On a machine without one, the real-browser
cases explicitly skip; such a run does not reproduce this Mac's qualification.
No browser is downloaded by the test or sidecar.

The supervised profile regression also runs without Chromium. An isolated
MCP subprocess uses a loopback HTTP/WebSocket CDP fixture and a process-launch
guard. It checks a missing and then mismatched profile marker, reconnects on
the same MCP process after the exact marker appears, and rejects an old tab ID
after restarting the controller. If the supervisor later stops and removes
its marker, the MCP reports the endpoint as unavailable again. Closing
either controller leaves the supervised endpoint untouched.
The controller checks whether the WebSocket can actually send before reuse,
including the interval before its close notification reaches the MCP process.

## Receiving products and remaining boundaries

The shared Agent-in-Chrome source is the upstream implementation consumed by
OpenAgent's host-tools facade. OpenAgent App and embedding hosts must acquire
and verify a newly built device-tools/host-tools bundle through their existing
capability adapters. These source tests do not modify an installed or published
bundle, forge release hashes or qualify any deployed consumer.

This work does not implement Codex's complete Playwright API, cloud/browser
selection service, user-browser pairing, credential handoff/recovery, protected
browser policy service, downloads/file-chooser integration, cross-origin iframe
locator API or MCP Apps rendering. Existing OpenAgent structured DOM helpers
operate in their selected document and open shadow roots; a frame-targeting
service is a separate feature. Page load waiting is bounded and is not proof
that a site's asynchronous application has finished loading. Real provider
login/CAPTCHA flows, native Windows/Linux UI, installed desktop applications,
and release packaging still require their own acceptance.
