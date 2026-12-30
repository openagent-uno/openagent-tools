# agent-in-chrome

The built-in browser capability. Drives a **dedicated** Chrome/Chromium/Brave/Edge
purely over the **Chrome DevTools Protocol (CDP)** — no browser extension, no
native-messaging host, no HTTP bridge. One connection to the browser (WebSocket
or inherited pipes), one flattened CDP session per tab.

## Why CDP instead of an extension

The previous design shipped a Chrome extension and reached it through native
messaging *or* an HTTP-polling bridge. That stack was fragile: MV3 service
workers suspend, `chrome.alarms` clamps polling to ~30 s, native-messaging
manifests broke when their `path` drifted, Google Chrome blocks
`--load-extension`, and the browser was launched eagerly at every server start.

Since the pool spawns exactly **one** shared `mcp-server.js` process and we own a
dedicated browser, none of that is needed. CDP gives us navigation, input,
screenshots, DOM/accessibility, console, network, and JS eval directly — the
same surface the extension wrapped, minus every failure mode above.

## Design guarantees

A trusted host without a usable GPU can set `OPENAGENT_CHROME_RENDERER=software`.
The default preserves Chromium's normal rendering selection. Software mode uses
SwiftShader/CPU rendering explicitly; it does not retry a failed browser, expose
a TCP debugger or change the host's confinement policy. Unknown values fail.
The Mac ARM boundary qualification uses the official standalone headless shell
and checks real DOM, screenshots, private pipes and denial of an outside file.
The complete graphical application can require additional host-owned graphics
resources even in headless mode; software rendering does not itself grant them.
`chrome-headless-shell` and `chrome-headless-shell.exe` use their native headless
engine on every platform, rather than requesting the separate unified engine.

Before confining a macOS browser, a trusted host can invoke
`node macos-host-requirements.js --binary /absolute/browser --profile /absolute/profile`.
The JSON descriptor declares the exact App Shim Mach registration name derived
from that browser's bundle identifier and profile. Chromium requires this IPC
even for headless operation. The host owns the decision to grant this literal
name. A separate narrow vendor rendezvous prefix is declared because Chromium
names those per-process endpoints using the child PID. The standalone headless
shell needs that rendezvous prefix but no App Shim service. The SDK never
installs policy or authorizes a host; the host must review the declared resources.

- **Lazy** — the browser launches on the *first browser tool call*, never at
  server startup. Nothing pops up until the agent decides to use it.
- **Owned reuse** — reconnect only when Chrome's `DevToolsActivePort` marker in
  this exact dedicated profile matches both the port and browser WebSocket path.
  An unrelated CDP service on the same port is never adopted.
- **Isolated + persistent profile** — a dedicated `user-data-dir` that never
  touches the user's real browser, and keeps cookies/logins so "log in to X"
  happens once.
- **No runtime browser download** — use `OPENAGENT_CHROME_BINARY` or an
  OS-installed Chrome/Chromium/Brave/Edge. Browser binaries must come from the
  user's normal signed package/software-update channel; mutable Chromium
  snapshots such as `LAST_CHANGE` are never fetched or executed.
- **No explicit WebDriver flag** — we launch the browser ourselves without
  `--enable-automation`. This does not make a CDP-controlled browser
  indistinguishable from a human-operated browser, and sites may still require
  interactive verification.
- **Clean shutdown** — the process that launched the browser terminates it on
  exit; a reused browser is left alone.

## Files (`host/`)

| file             | role                                                                 |
|------------------|----------------------------------------------------------------------|
| `mcp-server.js`  | MCP stdio server; tab/session management + all tool handlers.        |
| `browser.js`     | binary resolution, lazy launch, owned-CDP discovery, signed CRX3 verification. |
| `cdp.js`         | minimal CDP-over-`ws` client (flattened sessions, id/event routing). |
| `page-script.js` | in-page helpers (rows of a view, find, form_input, page text, element ids). |
| `page-view.js`   | one tab as the agent sees it: frames, refs, dialogs, settling, what changed. |
| `keys.js`        | key names → complete CDP key events (code, key code, text, editing command). |
| `session-tabs.js` | which agent session each tab belongs to.                            |
| `browser-advanced.js` | semantic tools (Playwright over the same connection).           |
| `navigation.js`  | `navigate` URL gate: http(s) and browser pages only, never local files. |

## Config (env)

- `OPENAGENT_CHROME_BINARY` — explicit browser executable path.
- `OPENAGENT_CHROME_CDP_PORT` — CDP remote-debugging port (default `18800`).
- `OPENAGENT_BROWSER_SESSION_IDLE_MS` (default 1800000) — after this long without
  a call, an agent session no longer holds its tabs (see "Tabs and sessions").
- `OPENAGENT_BROWSER_LOCATION=server` — describe this sidecar as a server-host
  browser when a product explicitly registers it as a durable host capability.
  Omitted for the normal App/CLI device capability. The flag changes only MCP
  instructions; it does not alter profile ownership or grant remote access.
- `OPENAGENT_CHROME_PROFILE_EXCLUSIVE=1` — the embedding host guarantees a single
  writer for this profile (for example one container at a time on a mounted
  volume). A Chromium `SingletonLock` naming another host is then stale and is
  removed before launch, instead of leaving the profile "in use by another
  computer" forever. Without it, locks are left to Chromium.
- `OPENAGENT_CHROME_CLOSE_GRACE_MS` (default 10000) — after `Browser.close`, how
  long a launched browser may take to flush cookies and release its profile lock
  before its process group is killed.
- `OPENAGENT_BROWSER_EXTERNAL=1` — attach to an independently supervised Chrome
  using its verified profile marker. The MCP reports
  `configured_browser_unavailable` until that exact endpoint is available and
  disconnects without closing it. A sidecar-owned browser still closes on exit.
- `OPENAGENT_CHROME_PROXY` — egress proxy for page traffic: `http://`, `https://`
  or `socks5://` URL. Loopback is always bypassed and WebRTC is limited to
  proxied UDP so it cannot reveal the host address. Credentials in the URL
  (`http://user:pass@host:port`, `socks5://user:pass@host:port`) are supported:
  Chromium accepts none on `--proxy-server` (and cannot authenticate to SOCKS5),
  so the sidecar starts a loopback relay (`proxy-relay.js`) that opens every
  tunnel through the upstream with those credentials. Chrome only sees
  `http://127.0.0.1:<cdp port + 1>`; credentials stay out of its command line
  and logs. A proxy/VPN *extension* (see below) remains an alternative for
  providers that only ship one.

Chrome, Chromium, Brave, or Edge must already be installed on every supported
OS/architecture unless `OPENAGENT_CHROME_BINARY` points at another trusted
Chromium-compatible executable. This includes Linux/Windows ARM64: Agent in
Chrome never substitutes an x64 snapshot or downloads a mutable fallback.

## Interactive session and live view

`openagent-browser-session` (device-tools console script, `host/browser-session.js`)
opens the same dedicated browser without a model — same profile, flags and egress
proxy — for a person to sign in, pass a site verification or configure the profile
once. It serves a WebSocket live view at `/live` (and `GET /health`):

- Authentication: `Authorization: Bearer $OPENAGENT_BROWSER_LIVE_TOKEN` (required,
  ≥ 32 characters). The host that started the session proxies its own users to it.
- Out: each frame is a **binary** WebSocket message (JPEG bytes); text messages are
  `{"type":"viewport","width","height"}`, `{"type":"page","url"}`, `{"type":"ready"}`,
  `{"type":"error"}`, `{"type":"closed","status"}`.
- Since Device Tools `1.0.0b23`, the initial `ready` message includes
  `"capabilities":["refresh_frame"]`. Check for that capability before sending
  `{"type":"refresh_frame"}`. Older sessions continue to stream ordinary frames.
  Use this request when resuming an idle viewer or checking an apparently frozen
  screen. A WebSocket pong and `/health` only indicate transport or process health.
- A refresh checks the renderer and restarts the screencast with the same size
  and quality settings. Even a static page produces a fresh binary JPEG.
  Show and acknowledge it like any other frame. Concurrent requests share a
  refresh and normal updates can continue while the page changes. The session
  does no periodic captures. A fresh image cannot confirm the effect of input.
- Flow control: after showing a frame the viewer sends `{"type":"frame_ack"}`; at most
  `--frames-in-flight` (1–4, default 2) frames are unacknowledged and newer frames
  replace the pending one. As of Device Tools `1.0.0b25`, a pending image is
  retried after 5 s of missing acknowledgements even if the page stays static.
  The viewer does not receive additional images while its transport is backed up.
  `--quality` (20–95,
  default 60) and `--max-width` (320–2560, default 1280) size the stream.
- With the `frame_target` capability, a `{"type":"frame_target","view":1}`
  message precedes the first JPEG of each document or tab on a connection.
  Associate the connection-local number with each subsequent JPEG at receipt.
  Set `view` on input to the number of the image actually drawn, even when
  another image has arrived but is still decoding. Preserve the press view
  through release. Stale gestures fail with `Browser page changed before input`
  and stale moves are dropped. Older clients without a view receive protection
  against changes since the last transmitted frame only. Do not retry inputs.
- In: `mouse` (`press|release|move`, `x`/`y` normalized 0–1), `wheel` (`dx`, `dy`),
  `text` (inserted text), `key` (Enter, Backspace, Tab, Escape, Delete, arrows,
  Home/End/PageUp/PageDown with modifiers), `navigate` (http/https), `back`, `done`.
- Use `key` with `Enter` for native activation of the focused control or form
  submission. `text` inserts characters into the focused field. A new viewer
  connection resumes the live session with its current page and focus.
- `done`, `--timeout` (30–86400 s) or SIGTERM close the browser cleanly so cookies
  are flushed; stdout ends with `{"status": ...}`. The view follows popups (OAuth).
  A popup takes over after its first frame. If it disappears before then, its
  opener stays live. The session tries to reattach on a lost target or a failed
  refresh, preferring the opener when the current tab closes. If recovery fails,
  the viewer receives an `error` message. Reconnect to the same session if
  needed. Never automatically replay a click, keystroke or form submission.

- Viewers may also use `input_trace` when the `ready` capabilities advertise it.
  Add `trace: "first"` on a pointer press, `trace: "last"` on its release,
  or `trace: "single"` on one special-key command. Opt in for one gesture on
  a connection. Receipts contain only the part, stage and two booleans. The
  stages are `received`, `accepted`, `rejected` and `timeout`. `targetChanged`
  compares the active target with the last streamed frame and the target at
  press/dispatch time. `dialog` means Chromium reported an open JavaScript
  dialog. This indication does not cover every browser-native UI. Receipt
  `accepted` is a CDP response and does not guarantee a web application acted.
  The viewer must never retry a gesture based on these receipts. The runner
  neither records nor returns input parameters, error strings or dialog contents
  in diagnostic receipts.

Run `node --test host/browser-session.test.mjs` from this directory after
`npm ci --ignore-scripts` in `host`. Set `OPENAGENT_TEST_LIVE_IDLE_MS=121000`
to check an idle connection before reconnecting. The Chromium fixture uses
a temporary profile and loopback pages for consecutive refreshes, focus, form
submission, repeated clicks and both short-lived and persistent popups.

```sh
OPENAGENT_BROWSER_LIVE_TOKEN=... OPENAGENT_CHROME_PROFILE_DIR=/profiles/chrome \
  openagent-browser-session --url https://example.com/login --listen 0.0.0.0:9300
```

Credentials typed by the person go to the site only; the session neither reads nor
stores them, and the agent never receives the live-view token.

## Extensions

The agent's browser always loads the builtin cosmetic tab-group extension, plus
any extensions the agent installs, from a persistent managed dir
(`~/.openagent/chrome-extensions/<id>/`). Tools: `install_extension` (Chrome Web
Store id or an unpacked path), `remove_extension`, `list_extensions`. Installing
a VPN/proxy *extension* (e.g. NordVPN) is the clean way to route the browser
through a chosen country: it handles its own proxy auth and persists its login
in the profile — no system VPN, no shim. Builtins can't be removed.

Web Store installs accept CRX3 only. Before extraction, Agent in Chrome checks
that the signed CRX id and the SHA-256-derived public-key id both equal the
requested store id, then verifies the RSA/ECDSA signature over the signed header
and complete ZIP payload. CRX2, an id mismatch, or any tampering is rejected.
An unpacked local directory remains an explicit local install and is not
represented as Web Store-authenticated content.

Web Store CRX3 packages are unpacked in-process by the standalone sidecar using
only the bundled Node runtime. The runtime does not require `unzip` or `tar`
from the host OS. Extraction rejects absolute/traversal paths, aliases,
duplicate paths, symlinks, special files, ZIP64/multi-disk archives, and
archives outside conservative entry/size limits before writing into an atomic
staging directory.

## Tools

`tabs_context_mcp`, `tabs_create_mcp`, `tabs_close_mcp`, `navigate`, `computer`
(click/type/key/scroll/screenshot/drag/hover/zoom), `browser_dialog`, `find`,
`read_page`, `get_page_text`, `form_input`, `javascript_tool`,
`read_console_messages`, `read_network_requests`, `resize_window`,
`upload_image`, `install_extension`, `remove_extension`, `list_extensions`, and
the [semantic tools](../../docs/browser-advanced.md).

`computer` `key` takes one or more combinations separated by spaces: `Enter`,
`shift+Tab`, `cmd+a`. `cmd` is the platform shortcut key (Control outside macOS).
An unknown key fails before anything is sent.

`navigate` accepts http(s) URLs (a bare host gets `https://`) and the browser's
own `about:`/`chrome:` pages. It refuses `file:`, `filesystem:`, `view-source:`,
`blob:`, `data:` and `javascript:`: the browser runs as the host account, so a
local-file URL would expose whatever that account can read (agent configuration,
mounted credentials). Pages cannot open local files themselves; Chromium blocks
page-initiated `file:` navigations, fetches and popups (covered by
`navigation.test.mjs` against a real browser). Hosts that want a browser-wide
backstop can also set the Chromium `URLBlocklist` policy to `["file://*"]`.

## Compact observations

Text is the normal result. Pixels come only from `screenshot`, `zoom`, or
`screenshot: true` on another `computer` action.

`read_page(filter="compact")` returns the current viewport: controls with their
value and state, headings, status messages and text, in up to 4,000 characters.

```text
Viewport 1280x800 y=0/3497
heading "Orders"
textbox "Search orders" = "chairs" [br4_8]
combobox "Status" = "Open" of "All|Open|Closed" [br4_9]
"Placed by Customer 0 on 12 March, 2 items, 0 EUR"
button "Archive" [br4_30]
```

- A ref such as `br4_30` names one element of one document. It fails with
  `stale_ref` after the element or the document is gone, and with
  `wrong_tab_ref` in another tab. Numbers are never reused for other elements.
- Frames (also from other sites) and shadow roots, open or closed, appear in
  place. Their refs work in `computer`, `form_input` and `read_page(ref_id=...)`.
- On the dedicated profile, use a bracketed page ref directly in the same tab.
  For the textbox above, call `form_input` with `ref: "br4_8"` and the new
  `value`. For the button, call `computer` with `action: "left_click"` and
  `ref: "br4_30"`. Both calls require the same `tabId`.
- `browser_action` and `browser_upload` accept a `locator` or the
  `element_ref` returned by `browser_locate`. Bracketed page refs in an
  observation are separate, even when the observation follows `browser_action`.
- Passwords, one-time codes and card data are shown only as filled or empty.
  Other field values are shown.
- Nothing is cut silently. The last lines say how many controls and text lines
  were left out and which `max_chars`, `offset` or tool returns them. Long text
  ends with the number of missing characters.
- `find` matches the words in the role, name, text or placeholder. It does not
  understand meaning. It reports the total, and says when a match is partial.
- `get_page_text` returns the main content in parts (`offset`, `max_chars`).

### What an action returns

`navigate`, `computer`, `form_input`, `browser_dialog`, `browser_action`,
`browser_upload` and `browser_file_chooser` take `observe`:

| Value | Text after the receipt |
| --- | --- |
| `changes` (default) | What changed in the viewport, or that nothing did. The whole view after a new document or a full scroll. |
| `compact` | The whole view. For `navigate`: as soon as the DOM is ready. |
| `none` | Only the receipt. |

The result is read when the page has settled: the requests started by the action
have ended, and since then the view has not changed for 150 ms. This is bounded to 2 s (10 s
while a new document loads). If the page is still changing then, the result says
so. It also reports tabs opened by the action, downloads and dialogs. If the page
cannot be read after an action was sent, the result says that the action must
not be repeated. The semantic tools give this text as a second content block, after
the JSON receipt.

`navigate` is an error when the address cannot be loaded, the server does not
answer or sends no page, or there is no history. An HTTP error status and an
unfinished load are part of the text. Addresses in compact results leave out
query values.

## Dialogs

`alert`, `confirm`, `prompt` and leave-page dialogs pause the page. The action
that opened one returns at once and describes it (`structuredContent.dialog`).
Until it is answered, other calls on that tab fail with `dialog_open`; other tabs
work. Answer with `browser_dialog(action="accept"|"dismiss", text=...)`. The
sidecar never answers a dialog itself. If a person or the browser did, the next
result says so.

## Background tabs

New tabs open in the background, and no tool activates a tab or a window. Each
tab in use is emulated as focused and visible (`Emulation.setFocusEmulationEnabled`),
so timers, animations, hover, drag, drag and drop, and modified scrolling work at
full speed there. A native drag and drop is delivered inside the page and never
reaches the desktop.

## Tabs and sessions

`tabs_close_mcp` closes one tab, or with `scope: "session"` every tab the session
opened. A page with unsaved input can object with a dialog. The browser always
keeps one tab.

A host that serves several agent sessions with one sidecar can put an opaque
session key in the call metadata:

```json
{"_meta": {"openagent/session": "opaque-session-key"}}
```

A tab then belongs to the session that opened it, including popups, or that first
changed it. Other sessions do not see it (`otherSessionTabs` gives the number) and
get `tab_in_use`. Actions that restart the browser or close its semantic layer
(`install_extension`, `remove_extension`, `browser_control` `detach`) get
`browser_in_use` while other sessions hold tabs. Calls without a key are the
host's own and are not restricted. The key separates cooperating sessions of one
principal. It is not an authorization boundary: cookies and logins are shared, so
different principals still need different profiles.

## Tests

From `host/`, after `npm ci --ignore-scripts`:

```sh
node --test --test-concurrency=1
```

The behaviour tests (`browser-keys`, `browser-dialogs`, `browser-actions`,
`browser-view`, `browser-tabs`, `browser-semantic`) start a headless Chromium with
a temporary profile and a port chosen by the browser, or pipes, on local pages.
They are skipped without a browser; `OPENAGENT_TEST_CHROME_BINARY` selects one.
They do not cover a headed window, because that would open one on the desktop.
`catalog.test.mjs` compares the recorded catalog with what the server lists.

## Site verification

A site's CAPTCHA or bot challenge is an access decision made by that site, not
an MCP connectivity failure. Let a person complete any required verification
in the same dedicated browser profile, then retry the requested tool action.
Do not claim that disabling the WebDriver flag guarantees access, impersonate
another browser through client-hint or hardware overrides, or move clearance
cookies between devices. Automated challenge completion is not a supported
browser capability.
