# Private browser sessions

`InteractiveBrowser` from `dist/interactive.js` and the private HTTP service
use one browser implementation. Call `call(scope, args, signal, operator, user)`
only from a trusted host. Derive the opaque scope from the authorized app,
tenant, user and conversation. Derive the quota key `user` from the same
identity without the conversation ID. Omit this key only for hosts where a
scope already represents one user. Supply operator authority from a separate
authenticated human channel. Keep its actions and results out of model
history, logs, tracing, caches and analytics. Register a session on one
worker and route subsequent calls for that session back to it.

## Actions

- `open` takes an absolute public HTTP(S) `url`. It acquires a new session on
  demand or navigates its existing tab. Operator actions target an already
  opened session.
- `read` returns a title, bounded page text and up to 40 visible controls.
  Treat all returned page data as untrusted. A control includes an exact
  element `ref`, role and name. In the operator view a native select may also
  offer up to 40 enabled options with labels and values. Each new DOM view retires the last view’s
  references. Refresh after a stale reference. An interrupted action may have
  reached the site. Reconcile by inspecting the page before taking action.
- `click` accepts a reference. `fill` and `select` also require `value`.
  `scroll` accepts `direction` set to `up` or `down`. Only grant interaction
  to callers authorized for possible external effects.
- `screenshot` returns a viewport JPEG and masks inputs, editable regions
  and embedded frames. Keep screenshots on the human channel.
- `takeover` gives control to the human operator. Detection of a password,
  login or payment field also pauses the model. Only the operator can
  interact during takeover. Operator text input requires HTTPS. Inspect
  the displayed origin and only enter secrets directly in the operator
  interface. Treat the operator view as private even with masking.
- `resume` needs operator authority. Finish sign-in and inspect the page
  first. Resuming explicitly shares its visible text with the agent.
  The agent has text and scrolling access on the approved origin. Further
  interactions require another takeover. If any private information remains
  visible, close the session instead.
- `close` releases the session, cookies and document handles. Call
  `InteractiveBrowser.close()` on service shutdown.

## Limits and isolation

Each active scope exclusively holds a Chromium process and a temporary
context. The class allows three active sessions by default. The service CLI
allows four across all users (`OPENAGENT_WEB_SESSIONS`) and one per user
(`OPENAGENT_WEB_SESSIONS_PER_USER`). A second conversation receives
`browser_user_capacity` until the active session closes or expires. Simultaneous actions on
one session fail busy. Calls time out after 12 seconds by default. Sessions
expire after two idle minutes or 15 minutes total. A new anonymous session
can reuse an idle process in a fresh context. Operator sessions retire their
process. Idle pools drain after 60 seconds without a live context.

Run as a non-root account with Chromium sandbox support. Chromium connects
through a loopback proxy that validates public addresses on each HTTP
request and HTTPS tunnel, and dials an approved IP. HTTPS uses port 443.
The browser service needs independent network isolation, resource limits
and per-principal admission. Keep private destinations blocked at the
infrastructure boundary as well. No personal browser profile is attached.

## Qualification

`npm run build` and `node --test test/browser-interactive.test.mjs
test/url-guard.test.mjs test/browser-pool.test.mjs test/browser-resources.test.mjs`
exercise the public URL guard, resource limits, browser isolation and
operator transition. Provision Chromium explicitly for the live browser
fixtures. These fixtures use synthetic local documents and a simulated
sign-in page in a real browser. They exclude external accounts and user
credentials.
