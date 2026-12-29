// Which agent session each tab belongs to.
//
// The host may put an opaque session key in the call metadata. A tab belongs
// to the session that opened it, or that first changed it, and another session
// can neither see nor use it. Calls without a key are the host's own and are
// not restricted. A session that has been idle for long no longer holds tabs.

import { BrowserOperationError } from "./page-view.js";

const IDLE_MS = 30 * 60 * 1000;

export class SessionTabs {
  constructor(idleMs = Number(process.env.OPENAGENT_BROWSER_SESSION_IDLE_MS)) {
    this.idleMs = idleMs > 0 ? idleMs : IDLE_MS;
    this.tabs = new Map(); // targetId -> { session, opened }
    this.seen = new Map(); // session -> time of its last call
  }

  touch(session) { if (session) this.seen.set(session, Date.now()); }

  /** Remember who uses a tab. `opened`: the session created it and may close it with its others. */
  claim(targetId, session, opened = false) {
    const current = this.tabs.get(targetId);
    if (opened || (session && this.owner(targetId) !== session)) this.tabs.set(targetId, { session, opened: opened || Boolean(current?.opened && current.session === session) });
  }
  /** A tab opened by a page belongs to whoever owns that page. */
  inherit(openerId, targetId) {
    const opener = this.tabs.get(openerId);
    if (opener) this.tabs.set(targetId, { ...opener, opened: true });
  }
  release(targetId) { this.tabs.delete(targetId); }

  owner(targetId) {
    const session = this.tabs.get(targetId)?.session;
    if (!session) return "";
    if (Date.now() - (this.seen.get(session) ?? 0) <= this.idleMs) return session;
    this.seen.delete(session);
    return "";
  }

  foreign(targetId, session) {
    const owner = session && this.owner(targetId);
    return Boolean(owner && owner !== session);
  }
  others(session) { return Boolean(session) && [...this.tabs.keys()].some((targetId) => this.foreign(targetId, session)); }
  opened(session) { return [...this.tabs].filter(([, tab]) => tab.opened && tab.session === session).map(([targetId]) => targetId); }

  check(targetId, session) {
    if (this.foreign(targetId, session)) throw new BrowserOperationError("tab_in_use", "This tab belongs to another agent session. Open your own with tabs_create_mcp.");
  }
  checkAlone(session) {
    if (this.others(session)) throw new BrowserOperationError("browser_in_use", "Other agent sessions have tabs in this browser, and this would interrupt them. Try again when they have finished.");
  }
}
