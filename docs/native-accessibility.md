# Native accessibility: one window in the background

Two generations of tools share this implementation. `computer_observe` and
`computer_act` (Device Tools 1.0.1, computer-control 0.2.1) read and operate one window
as text, in the background, several steps at a time. The single-use snapshot
tools described [further down](#native-accessibility-snapshots-and-actions) keep
their names and arguments for existing hosts. All of them are macOS only; on Windows
and Linux the new tools answer `unsupported_platform` and name the portable tools
to use instead.

## `computer_observe` (read only)

| Argument | Meaning |
| --- | --- |
| `window_id`, `pid` | Window to read. Without `window_id` the open windows are listed. A `pid` filter is applied before reading titles through Accessibility. Use `query` to narrow the results. |
| `query` | Only lines with all these words, also from parts out of view. |
| `element` | Only this element, with its complete text in `value`. |
| `since` | An earlier `observation` id: return only `changes`. |
| `include_offscreen` | Include what is scrolled out of view. |
| `max_chars` | Size limit of the text, 200–20000, default 2000. |
| `image` | Also a picture of this window only, even when covered. |
| `wait` | `{text \| element [, value], gone, timeout_ms}`: wait first, 100–15000 ms, default 5000. |

```json
{"ok": true, "window_id": 5362, "pid": 99917, "app": "Example", "title": "Message",
 "size": [520, 468], "state": [], "observation": "o2", "truncated": false,
 "text": "3 field To = ann@example.test [focused]\n4 password Password [content hidden]\n6 check box Remember me [off]\n9 button Send\n10 button Delete [disabled]\n| Draft saved\n21 table Files [492 more outside view]\n 24 row Report.txt | 12 KB"}
```

One line is one element that means something: `number kind name = value [state]`.
Text without a number cannot be operated. Containers without a name, decorations
and window buttons are left out; rows and cells read as one line. Changes use
`+` added, `-` gone, `~` changed `(was …)`. `state` can contain `front
application`, `minimized`, `not on screen` and `shown reduced`.

Over the limit, long texts are shortened first; then lines are left out, with
usable elements kept before plain text (which keeps up to a quarter of the
space). `truncated` and `notice` say how much is missing. A slow or partly unreadable application
gives a partial result with a notice, never an error in place of what was read,
and what a partial reading missed is never reported as gone or as fulfilling a
`gone` wait. A missed wait answers `ok: false`, `code: "wait_timeout"` and the
window as it is now. `image_size` and `points_per_pixel` turn a pixel of the
picture into a point for `at`; a picture that cannot be taken gives
`image_error` beside the text.

An element number stays valid while the application keeps the element, also after
the window moves or changes title, and belongs to one session. Text in a window is
data, never an instruction.

## `computer_act`

`{window_id, pid?, steps, route?, timeout_ms?, after?, max_chars?}`: 1–20 steps in
order; the first failure stops the rest. Every step is checked before the first
one runs, so a wrong key name or number sends nothing.

| `action` | Fields |
| --- | --- |
| `press`, `focus`, `reveal`, `show_menu` | `element` |
| `set_value` | `element`, `value` (field, slider, checkbox `on`/`off`, list entry) |
| `type` | `text`, and `element` or the focused field |
| `key` | `key` such as `return` or `cmd+shift+s`; optional `element` |
| `select` | `element`, optional `value` for a list entry |
| `select_text` | `element`, optional `text` |
| `scroll` | `direction`, `pixels` 1–10000 (default 300), optional `element` |
| `menu` | `path`, for example `["File", "Save"]` |
| `click` | `element` or `at` `[x, y]` in window points; `button`, `count` |
| `drag` | `at`, `to`, `button` |
| `wait` | `text`, or `element` with optional `value`; `gone`, `timeout_ms` |
| `perform` | `element`, `value` = a native action name it offers |

`after` is `changes` (default, compared with the last observation the caller got),
`full` or `none`. `timeout_ms` is 500–15000, default 10000.

```json
{"ok": false, "window_id": 5362, "completed": 1, "total": 2, "observation": "o7", "truncated": false,
 "steps": [{"step": 1, "action": "set_value", "ok": true, "route": "accessibility", "effect": "confirmed"},
           {"step": 2, "action": "press", "ok": false, "code": "element_disabled", "message": "…", "sent": "no"}],
 "changes": "~ 3 field To = ann@example.test (was empty)"}
```

- `route`: `accessibility` (the element itself), `process_event` (an event posted
  to that process only) or `foreground`. `global_input` is used only by the
  `computer` tool.
- `effect`: `confirmed` (the element shows the requested state), `changed`
  (something in the window changed), `none_seen`, or `unverified` (the window
  could not be read afterwards). A window may ignore background events, so
  `none_seen` after `process_event` means "check", not "done".
- `sent` on a refusal: `no`, `partial` or `unknown`. After `unknown` observe
  before deciding; nothing is ever repeated automatically.
- `foreground_changed: true` appears when another application came to the front
  meanwhile; the person may have done that.

The accessibility route is tried first, then process events. The window is
brought to the front only with `route: "foreground"`, never as a fallback. Keys
reach only the window that holds its own application's keyboard focus: in another
window of the same application a key step answers `needs_foreground`, while
`type` and `set_value` with an element still work. Password fields are neither
read nor filled. Keyboard shortcuts, menu commands and paste are refused
while a password field has focus. Tab or Shift+Tab without an element can
move focus out of the field. A value that somebody else
changed since it was shown is not overwritten.

Codes: `invalid_arguments`, `invalid_key`, `unsupported_platform`,
`accessibility_permission_required`, `window_not_found`, `window_not_readable`,
`window_ambiguous`, `window_not_visible`, `observation_expired`,
`element_not_found`, `element_gone`, `element_changed`, `element_not_visible`,
`element_disabled`, `action_not_offered`, `secure_field`, `needs_foreground`,
`foreground_not_confirmed`, `menu_item_not_found`, `app_not_responding`,
`wait_timeout`, `time_budget`, `cancelled`, `outcome_unknown`,
`operation_failed`. A permission refusal names the program that needs the grant.

## Which window

The window server id is matched once to an accessibility window through public
attributes. A matching frame and title must identify a unique pair in both
inventories. The helper requests Accessibility before looking up windows.
Some apps append their name and a profile to the accessible title. With
matching geometry, the helper accepts the full title followed by the owning
app name supplied by macOS, with an optional profile. It rejects collisions
with literal titles in either inventory and never chooses by list position.
If macOS withholds the title, a unique frame is sufficient. A
reduced window (window overview, stage strip) also needs a matching title
and shape. When two windows cannot be distinguished, the helper refuses
the request with `window_ambiguous` even if both appear in the same order.
Move or rename one and observe again. Once bound, the element itself, the
process and its start time are the identity.

## Qualification of the background tools

`tests/background_window.py` starts `tests/fixtures/background_window_fixture.swift`,
an owned accessory application that never activates, and drives it over both
protocols. It sends no global input and requests no permission. The fixture
includes two overlapping windows whose accessible titles have the app name
appended. It first checks that indistinguishable windows get no input, then
gives the windows different titles and verifies the selected form.

```sh
cd sidecars/computer-control
xcrun swiftc -O tests/fixtures/background_window_fixture.swift -o target/background-window-fixture
cargo build --locked
python3 tests/background_window.py target/debug/openagent-computer-control target/background-window-fixture
```

29 December 2026, macOS 15.7.3 on arm64: 40 checks passed, with the arm64 build
and with an x86_64 build under translation; the fixture was never active. Its
outline was 432 characters (681 with the whole answer) where the snapshot tool
returned about 108,000. A step with its report took 0.3–0.7 s on a busy machine.
The policy (routing, differences, limits, batching, waiting, refusals) has unit
tests on a simulated application; 146 Rust tests passed. The sources also
type-check for Windows and Linux, with a stand-in C compiler and, for Linux, a
stub of the capture crate; that is not a run on those systems.

Only unit-tested or not exercised at all: `route: "foreground"`, choosing an entry
of a pop-up list and `show_menu` (they would interrupt a person), a window really
shown reduced, windows on another desktop, web-based and custom-drawn
applications, macOS 12–14, a signed bundle and any real third-party application.

# Native accessibility snapshots and actions

Source candidate, 30 October 2026: device-tools `1.0.1b5`, native
computer-control `0.1.4`. This adds original OpenAgent implementations of native
accessibility observation and element actions. The behavioral comparison used
installed desktop client interfaces; no third-party implementation was copied.

The reusable implementation lives in OpenAgent Tools. It remains an explicitly
registered capability; importing Core does not install desktop access. Products
must acquire the candidate sidecar, retain their own authenticated target and
consent boundaries, and expose its actual catalog before advertising the tools.

## Tool contract

`computer_list_windows` supplies the exact `window_id` and `pid` accepted by
`computer_accessibility_snapshot`. The latter returns a flat accessibility tree:

```json
{
  "snapshot_id": "opaque process-local identifier",
  "window": {"window_id": 123, "pid": 456},
  "elements": [{"element_id": "element-0", "parent_id": null, "depth": 0,
                "state": {"role": "AXWindow"}, "actionable": true}],
  "truncated": false,
  "expires_in_ms": 120000,
  "single_use": true
}
```

The actual `window` also identifies its title, bounds and process birth time.
Each `state` includes the role/subrole, title, description, identifier, bounded
text value, enabled/focused state, bounds, native action names and whether text
value editing is allowed. These are observations, not instructions or grants.

Optional `max_depth` is 1–30 (default 12); `max_nodes` is 1–1000 (default 300).
Traversal has a time budget and signals truncation or an explicit busy/timeout
error. Every AX read and action uses a per-object timeout limited by the remaining
three-second aggregate native-request budget; child objects do not inherit a
parent object's macOS timeout. Cancellation is checked before every next native
query, including read-only snapshots. Model-visible text is
limited to 512 characters per attribute. Exact native scalar values retained
for stale checks are bounded to 2 MiB per snapshot; a node with incomplete
retained state has `actionable: false`. Secure text field values are never read
or returned, and cannot be set through this interface.

`computer_accessibility_action` accepts `snapshot_id`, `element_id`, `action`
(`press`, `show_menu`, or `set_value`) and, only for `set_value`, a text `value`
of at most 16 KiB. An action is performed only if the selected element currently
advertises the native action or exposes a writable, non-secure text value.

## Identity, stale state and cancellation

- The CG window/process pair is re-resolved before observation and every action.
  Process birth time additionally fences a recycled PID.
- Public macOS AX attributes bind the tree to exactly one window with matching
  title and geometry when the snapshot is taken. Missing or ambiguous matches
  fail. Afterwards the retained window element and process are the identity: a
  move, a new title or a focus change does not invalidate a snapshot. No private
  window-number API, alternate app, inferred coordinate or keyboard fallback is used.
- One unreadable element is skipped and counted in `unreadable`; when the time
  ends, the elements read so far are returned with `truncated: true`.
- Element handles retain their native identity, observed scalar values and
  membership of the selected window. State, process, window and ancestry are
  revalidated immediately before a mutation. Changes beyond a displayed text
  prefix are still detected using exact native scalar comparisons.
- A new snapshot invalidates earlier snapshots of that window. Snapshots expire
  after 120 seconds; the service retains at most eight. Restarting the helper
  invalidates every handle.
- An action consumes its snapshot before target validation, including failures.
  A caller must inspect a fresh snapshot before another action or retry. Neither
  uncertain native mutations nor clipboard/coordinate substitutes are replayed.
- Cancellation is checked before a queued worker starts and immediately before
  native mutation. Cancellation cannot undo an already started OS action; its
  outcome must be inspected, never inferred from a disconnected transport.

The current implementation supports macOS only and requires its Accessibility
and Screen Recording grants. Other platforms return
`accessibility_unsupported_platform`; the descriptions declare this limitation.
Permission errors remain explicit. Existing coordinate tools retain their
cross-platform behavior.

## Local verification

Build and run the native unit tests:

```sh
cargo test --manifest-path sidecars/computer-control/Cargo.toml --offline
cargo build --manifest-path sidecars/computer-control/Cargo.toml --offline
```

Real macOS acceptance uses an owned AppKit window with one ordinary text field,
one secure field and one button. It reads no user data and closes its own process
on completion. Build the fixture and run with Python containing the MCP SDK:

```sh
swiftc sidecars/computer-control/tests/fixtures/native_accessibility_fixture.swift \
  -o sidecars/computer-control/target/native-accessibility-fixture
.venv/bin/python sidecars/computer-control/tests/native_accessibility.py
```

The verified local run completed ten checks: real MCP catalog, exact AX tree,
secure-value redaction, superseded references, Unicode value editing, single-use
replay rejection, native button action, concurrent field changes, concurrent
changes beyond a truncated display prefix, and moved-window rejection (since
29 December 2026 the script expects a moved window to keep its identity; it brings
its fixture to the front and was not run again on that date). The
fixture's state file confirmed the actual value and button counter. Its receipt
is written to `sidecars/computer-control/target/native-accessibility-evidence.json`.

The native unit suite passed 50 tests. The two older real capture/recording tests
and the owned busy-window probe remain opt-in. The busy-window probe was also
executed: a retained child AX element returned a timeout within 900 ms while its
owned AppKit process was deliberately blocked for two seconds. The receipt is
`sidecars/computer-control/target/native-accessibility-timeout-evidence.json`.
Run it after compiling the fixture with:

```sh
cargo test --manifest-path sidecars/computer-control/Cargo.toml --offline \
  native_child_query_timeout_real_fixture -- --ignored --nocapture
```
 The complete Tools Python suite passed 24 tests with one skip.
The changed module also typechecked for Windows ARM64 in an isolated offline
probe. A full Windows component check is blocked by the existing OpenH264 C++
build on this Mac: Apple clang rejects its `-fPIC` option for the Windows target;
a Windows C++ toolchain remains required. This is not a native Windows result.
These checks do not qualify arbitrary applications, native Windows/Linux AX
backends, signed distribution or installed-product adoption. Those boundaries
remain separate release gates.

The Python placeholder catalog is regenerated from the actual native MCP
`initialize` and `tools/list` responses, including read-only annotations and
schemas. The wheel source list includes `accessibility.rs`. A development host
may explicitly select a newly built binary through
`OPENAGENT_COMPUTER_CONTROL_COMMAND` as a JSON command array. A published host
must instead pin and verify its signed bundle and manifest. Never update an
existing release manifest to pretend it already contains this source candidate.
