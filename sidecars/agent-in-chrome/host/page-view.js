// One tab as the agent sees it: frame documents, element refs, dialogs,
// requests in flight, and the short text that says what an action changed.
//
// A ref is "<document>_<number>", for example "k7f_12". The document part is
// allocated here once per document and never reused in this process, so a ref
// from another tab, frame or earlier page cannot select a new element.

import { randomInt } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { PAGE_SCRIPT, PAGE_SCRIPT_VERSION } from "./page-script.js";

export class BrowserOperationError extends Error {
  constructor(code, message, details = {}) { super(message); this.code = code; this.details = details; }
}

/** An action or script is suspended because the page opened a dialog. */
export class DialogInterrupt extends BrowserOperationError {
  constructor(dialog, dispatched) {
    super("dialog_open", dialogText(dialog), { dialog: dialogState(dialog) });
    this.dispatched = dispatched;
  }
}

const MAX_FRAMES = 16;
const QUIET_MS = 150;
const SETTLE_MS = 2000;
const NAVIGATION_MS = 10000;
const REQUEST_TYPES = new Set(["XHR", "Fetch", "Script"]);
const RETRY = /context was destroyed|cannot find context|navigated or closed|page_loading/i;

// Start at a random point so refs kept from an earlier process do not match.
let nextDocument = randomInt(36 ** 2, 36 ** 3);

export function dialogState({ type, message, defaultPrompt }) {
  return { type, message, ...(type === "prompt" ? { default_text: defaultPrompt } : {}) };
}
export function dialogText(dialog) {
  const answer = dialog.type === "beforeunload" ? "accept leaves the page, dismiss stays on it"
    : dialog.type === "alert" ? "accept closes it" : dialog.type === "prompt" ? "accept with text, or dismiss" : "accept or dismiss";
  return `Dialog open: ${dialog.type}${dialog.message ? " " + JSON.stringify(dialog.message) : ""}. The page is paused. Answer it with browser_dialog (${answer}).`;
}

/** Address without query values, which can carry tokens. */
export function shortUrl(value) {
  try {
    const url = new URL(value);
    if (!/^https?:$/.test(url.protocol)) return String(value).slice(0, 200);
    const hash = /^#[^=?&]{1,80}$/.test(url.hash) ? url.hash : url.hash ? "#…" : "";
    return (url.origin + url.pathname).slice(0, 300) + (url.search ? "?…" : "") + hash;
  } catch { return String(value ?? "").slice(0, 200); }
}

const line = (row) => "  ".repeat(row.indent) + row.text + (row.ref ? ` [${row.ref}]` : "");
const unfocused = (text) => text.replace(/ focused(?=$| )/, "");
const size = (rows) => rows.reduce((sum, row) => sum + line(row).length + 1, 0);

/** Fit rows into a budget without starving page text, and count what is left out. */
export function fitRows(rows, budget) {
  const costs = rows.map((row) => line(row).length + 1);
  const keep = new Set();
  let used = 0;
  const take = (wanted, limit) => rows.forEach((row, index) => {
    if (!keep.has(index) && wanted(row) && used + costs[index] <= limit) { keep.add(index); used += costs[index]; }
  });
  const isText = (row) => row.kind === "t";
  take((row) => !isText(row), rows.some(isText) ? budget * 0.75 : budget);
  take(isText, budget);
  take((row) => !isText(row), budget);
  const left = rows.filter((row, index) => !keep.has(index));
  return { rows: rows.filter((row, index) => keep.has(index)), controls: left.filter((row) => !isText(row)).length, texts: left.filter(isText).length };
}

export function renderCompact(view, maxChars = 4000) {
  const [width, height, y, extent] = view.page.view;
  const fitted = fitRows(view.rows, maxChars);
  const notes = [];
  const omitted = [fitted.controls && `${fitted.controls} controls or headings`, fitted.texts && `${fitted.texts} text lines`].filter(Boolean);
  if (omitted.length) notes.push(`… truncated: ${omitted.join(" and ")} left out. Read them with read_page filter:"compact" max_chars:${Math.min(100000, Math.ceil(size(view.rows) / 500) * 500 + 500)}, or use find.`);
  if (view.more) notes.push(`… ${view.more} more rows in this viewport were not listed. Use find or ref_id.`);
  if (view.deeper) notes.push(`… ${view.deeper} deeper subtrees left out by depth. Use a larger depth or ref_id.`);
  if (view.unread) notes.push(`… ${view.unread} frames could not be read.`);
  return [`Viewport ${width}x${height} y=${y}/${extent}`, ...fitted.rows.map(line), ...notes].join("\n");
}

export function renderDocument(view, { maxChars = 40000, offset = 0 } = {}) {
  const total = view.rows.length;
  let end = offset, used = 0;
  while (end < total) {
    const cost = line(view.rows[end]).length + 1;
    if (used + cost > maxChars) break;
    used += cost; end++;
  }
  // A single row larger than the budget must not stop the paging.
  let clipped = "";
  if (end === offset && end < total) { clipped = line(view.rows[end]).slice(0, maxChars) + "… (row truncated)"; end++; }
  const out = clipped ? [clipped] : view.rows.slice(offset, end).map(line);
  if (offset || end < total) out.push(`… truncated: rows ${offset}-${end} of ${total}.` + (end < total ? ` Continue with offset:${end}, or narrow with ref_id.` : ""));
  if (view.more) out.push(`… ${view.more} more elements were not scanned. Narrow with ref_id or find.`);
  if (view.deeper) out.push(`… ${view.deeper} deeper elements left out by depth. Use a larger depth or ref_id.`);
  if (view.unread) out.push(`… ${view.unread} frames could not be read.`);
  const [width, height] = view.page.view;
  return out.join("\n") + `\n\nViewport: ${width}x${height}`;
}

/** What differs between two compact views of one document. */
export function difference(before, after) {
  const key = (row) => row.ref || row.kind + row.text;
  const count = (rows) => rows.reduce((map, row) => map.set(key(row), (map.get(key(row)) || 0) + 1), new Map());
  const old = count(before), now = count(after);
  const text = new Map(before.filter((row) => row.ref).map((row) => [row.ref, row.text]));
  const added = [], changed = [], removed = [];
  for (const row of after) {
    const k = key(row);
    if (!old.get(k)) added.push(row);
    else {
      old.set(k, old.get(k) - 1);
      if (row.ref && unfocused(text.get(row.ref)) !== unfocused(row.text)) changed.push(row);
    }
  }
  for (const row of before) {
    const k = key(row);
    if (now.get(k)) now.set(k, now.get(k) - 1); else removed.push(row);
  }
  // A re-rendered control keeps its text and gets a new ref: only the new row matters.
  const fresh = new Set(added.map((row) => row.text));
  return { added, changed, removed: removed.filter((row) => !fresh.has(row.text)) };
}

export class PageView {
  constructor(controller, sess) {
    this.controller = controller;
    this.sess = sess;
    this.frames = new Map(); // frameId -> document
    this.children = new Map(); // child sessionId -> stop listening
    this.settingUp = new Set();
    this.requests = new Map(); // requestId -> { at, type }
    this.answered = 0; // when the last script or data request ended
    this.dialog = null;
    this.waiters = new Set();
    this.notices = []; // events not yet reported to the agent
    this.suspended = null; // view from before an action that a dialog suspended
    this.seen = new Map(); // agent session -> rows it last received
    this.commits = 0; // main-frame documents
    this.moves = 0; // address changes inside one document
    this.pending = false;
    this.closed = false;
  }

  send(method, params, options) { return this.controller.send(method, params, this.sess, options); }

  // ── Events ────────────────────────────────────────────────────────────────
  listen(sid) {
    const { connection } = this.sess;
    const offs = [];
    const on = (method, handler) => offs.push(connection.on(method, handler, sid));
    on("Runtime.executionContextCreated", ({ context }) => {
      const { isDefault, frameId } = context.auxData || {};
      if (!isDefault || !frameId) return;
      this.forget((doc) => doc.frameId === frameId);
      this.frames.set(frameId, { view: this, frameId, sid, contextId: context.id, label: null, injected: false, children: new Map(), parent: null });
    });
    on("Runtime.executionContextDestroyed", ({ executionContextId }) => this.forget((doc) => doc.sid === sid && doc.contextId === executionContextId));
    on("Runtime.executionContextsCleared", () => this.forget((doc) => doc.sid === sid));
    on("Page.javascriptDialogOpening", ({ type, message, defaultPrompt }) => {
      if (this.dialog) return;
      this.dialog = { type, message: String(message || "").slice(0, 1000), defaultPrompt, sid };
      this.dialog.done = new Promise((resolve) => { this.dialog.closed = resolve; });
      for (const waiter of [...this.waiters]) waiter(this.dialog);
    });
    on("Page.javascriptDialogClosed", ({ result, userInput }) => {
      const dialog = this.dialog;
      if (!dialog) return;
      this.dialog = null;
      dialog.closed();
      // Closed by the browser or by a person at the window, not by this agent.
      if (!dialog.answered) this.notices.push(`Dialog ${dialog.type} ${JSON.stringify(dialog.message)} was already answered ${result ? "OK" : "Cancel"}${userInput ? " with text" : ""}, not by you.`);
    });
    on("Page.downloadWillBegin", ({ suggestedFilename }) => this.notices.push(`Download started: ${JSON.stringify(String(suggestedFilename || "").slice(0, 200))}.`));
    on("Network.requestWillBeSent", ({ requestId, type }) => { this.requests.set(requestId, { at: Date.now(), type }); });
    for (const event of ["Network.loadingFinished", "Network.loadingFailed"]) on(event, ({ requestId }) => {
      if (REQUEST_TYPES.has(this.requests.get(requestId)?.type)) this.answered = Date.now();
      this.requests.delete(requestId);
    });
    on("Target.attachedToTarget", ({ sessionId, targetInfo }) => {
      if (targetInfo.type !== "iframe") return;
      const stop = this.listen(sessionId);
      this.children.set(sessionId, stop);
      const setup = this.enable(sessionId).catch(() => {}).finally(() => this.settingUp.delete(setup));
      this.settingUp.add(setup);
    });
    on("Target.detachedFromTarget", ({ sessionId }) => {
      this.children.get(sessionId)?.();
      this.children.delete(sessionId);
      this.forget((doc) => doc.sid === sessionId);
    });
    return () => { for (const off of offs.splice(0)) off(); };
  }

  /** Domains every document session needs, page or out-of-process frame. */
  async enable(sid) {
    const send = (method, params = {}) => this.sess.connection.send(method, params, sid);
    await Promise.all([
      send("Page.enable"),
      send("Page.addScriptToEvaluateOnNewDocument", { source: PAGE_SCRIPT }).catch(() => {}),
      send("Runtime.enable"),
      send("Network.enable", { maxTotalBufferSize: 0, maxResourceBufferSize: 0 }).catch(() => {}),
      send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: false, flatten: true, filter: [{ type: "iframe" }] }).catch(() => {}),
    ]);
  }

  dispose() {
    this.closed = true;
    this.dialog?.closed();
    for (const stop of this.children.values()) stop();
    this.children.clear();
    this.forget(() => true);
  }

  forget(matches) {
    for (const [frameId, doc] of this.frames) if (matches(doc)) {
      this.frames.delete(frameId);
      if (doc.label) this.controller.documents.delete(doc.label);
    }
  }

  /** Settle with the command, or stop waiting as soon as the page opens a dialog. */
  untilDialog(pending, dispatched = true) {
    return new Promise((resolve, reject) => {
      const waiter = (dialog) => finish(reject, new DialogInterrupt(dialog, dispatched));
      const finish = (settle, value) => { this.waiters.delete(waiter); settle(value); };
      this.waiters.add(waiter);
      pending.then((value) => finish(resolve, value), (error) => finish(reject, error));
    });
  }

  // ── Documents and refs ────────────────────────────────────────────────────
  main() {
    const doc = this.frames.get(this.sess.mainFrame);
    if (this.closed) throw new BrowserOperationError("tab_closed", "The tab is closed.");
    if (!doc) throw new BrowserOperationError("page_loading", "page_loading: the page has no document yet.");
    return doc;
  }

  async run(doc, expression, { returnByValue = true } = {}) {
    const evaluate = async (source, byValue) => {
      const response = await this.send("Runtime.evaluate", { expression: source, contextId: doc.contextId, returnByValue: byValue }, { sid: doc.sid });
      if (response.exceptionDetails) throw new Error(response.exceptionDetails.exception?.description?.split("\n")[0] || response.exceptionDetails.text || "page function error");
      return response.result;
    };
    if (!doc.injected) {
      const present = await evaluate(`window.__openagentChrome?.version === ${PAGE_SCRIPT_VERSION}`, true);
      if (!present.value) await evaluate(PAGE_SCRIPT + ";0", true);
      doc.injected = true;
    }
    const result = await evaluate(expression, returnByValue);
    return returnByValue ? result.value : result;
  }
  call(doc, name, ...args) { return this.run(doc, `window.__openagentChrome.${name}(${args.map((arg) => JSON.stringify(arg) ?? "undefined").join(",")})`); }

  refFor(doc, id) {
    if (!doc.label) {
      doc.label = (nextDocument++).toString(36);
      this.controller.documents.set(doc.label, doc);
    }
    return `${doc.label}_${id}`;
  }

  resolveRef(ref) {
    const match = /^\[?([0-9a-z]{2,10})_(\d{1,9})\]?$/.exec(String(ref));
    const doc = match && this.controller.documents.get(match[1]);
    if (!doc) throw new BrowserOperationError("stale_ref", `Ref "${String(ref).slice(0, 80)}" does not belong to a current document. Get a new one with find or read_page.`);
    if (doc.view !== this) throw new BrowserOperationError("wrong_tab_ref", `Ref "${ref}" belongs to another tab.`);
    return { doc, id: Number(match[2]) };
  }
  gone(ref) { return new BrowserOperationError("stale_ref", `The element of ref "${ref}" is no longer on the page. Get a new one with find or read_page.`); }

  /** The document shown inside a frame element, in whatever process it runs. */
  async childDocument(doc, id) {
    let frameId = doc.children.get(id);
    if (!frameId) {
      const { objectId } = await this.run(doc, `window.__openagentChrome.resolve(${id})`, { returnByValue: false });
      if (!objectId) return null;
      const { node } = await this.send("DOM.describeNode", { objectId }, { sid: doc.sid });
      void this.send("Runtime.releaseObject", { objectId }, { sid: doc.sid }).catch(() => {});
      frameId = node.frameId;
      if (!frameId) return null;
      doc.children.set(id, frameId);
    }
    if (!this.frames.has(frameId) && this.settingUp.size) await Promise.race([Promise.all(this.settingUp), delay(1000)]);
    const child = this.frames.get(frameId);
    if (child) child.parent = { doc, id };
    return child || null;
  }

  /** Hand closed shadow roots to the page helper. The page itself cannot reach them. */
  async openClosedRoots(doc) {
    const { objectId } = await this.run(doc, "window.__openagentChrome.takeHosts()", { returnByValue: false });
    const options = { sid: doc.sid };
    const { result } = await this.send("Runtime.getProperties", { objectId, ownProperties: true }, options);
    let opened = false;
    for (const { value } of result.filter((item) => /^\d+$/.test(item.name) && item.value?.objectId)) {
      const { node } = await this.send("DOM.describeNode", { objectId: value.objectId }, options);
      const root = node.shadowRoots?.find((item) => item.shadowRootType === "closed");
      if (!root) continue;
      const { object } = await this.send("DOM.resolveNode", { backendNodeId: root.backendNodeId, executionContextId: doc.contextId }, options);
      await this.send("Runtime.callFunctionOn", { objectId: value.objectId, arguments: [{ objectId: object.objectId }],
        functionDeclaration: "function (root) { window.__openagentChrome.openClosedRoot(this, root); }" }, options);
      opened = true;
    }
    void this.send("Runtime.releaseObject", { objectId }, options).catch(() => {});
    return opened;
  }

  async snapshot(doc, options) {
    let page = await this.call(doc, "snapshot", options);
    // Nested closed roots become visible one level at a time.
    for (let level = 0; page.hosts && level < 4 && await this.openClosedRoots(doc).catch((error) => { if (error instanceof DialogInterrupt) throw error; }); level++) {
      page = await this.call(doc, "snapshot", options);
    }
    return page;
  }

  /** Rows of a document or subtree with the content of its frames in place. */
  async collect({ filter = "all", depth, ref } = {}) {
    const out = { rows: [], more: 0, deeper: 0, unread: 0, page: null };
    let frames = 0;
    const visit = async (doc, options, indent) => {
      const page = await this.snapshot(doc, options);
      if (page.error) throw this.gone(ref);
      out.page ??= page;
      out.more += page.more; out.deeper += page.deeper;
      for (const [kind, own, text, id, origin] of page.rows) {
        const row = { kind, indent: indent + own, text, ref: id ? this.refFor(doc, id) : "" };
        out.rows.push(row);
        if (kind !== "f") continue;
        try {
          const child = ++frames <= MAX_FRAMES ? await this.childDocument(doc, id) : null;
          if (!child) { out.unread++; continue; }
          const clip = options.clip || [0, 0, page.view[0], page.view[1]];
          await visit(child, { filter, depth, clip: origin && [clip[0] - origin[0], clip[1] - origin[1], clip[2] - origin[0], clip[3] - origin[1]] }, indent + own + 1);
        } catch (error) {
          if (error instanceof DialogInterrupt || error.name === "AbortError" || error.name === "TimeoutError") throw error;
          out.unread++;
        }
      }
    };
    const start = ref ? this.resolveRef(ref) : { doc: this.main() };
    await visit(start.doc, { filter, depth, ref: start.id }, 0);
    return out;
  }

  /** Viewport point of a ref in tab coordinates, checked against what covers it. */
  async point(ref) {
    let { doc, id } = this.resolveRef(ref);
    let point = await this.call(doc, "getPoint", id);
    for (let parent = doc.parent; !point.error && parent; parent = parent.doc.parent) {
      if (parent.doc !== this.frames.get(parent.doc.frameId)) throw this.gone(ref);
      point = await this.call(parent.doc, "framePoint", parent.id, point.x, point.y);
    }
    if (point.error === "gone") throw this.gone(ref);
    if (point.error) throw new BrowserOperationError("target_not_actionable", `Ref "${ref}" cannot be used now: ${point.error}.`);
    return point;
  }

  async find(query) {
    const out = { total: 0, matches: [] };
    let frames = 0;
    const visit = async (doc, where) => {
      const found = await this.call(doc, "findElements", query);
      out.total += found.total;
      for (const { id, ...match } of found.matches) out.matches.push({ ...match, ref: this.refFor(doc, id), where });
      for (const id of found.frames) {
        if (++frames > MAX_FRAMES) return;
        const child = await this.childDocument(doc, id);
        if (child) await visit(child, true).catch((error) => { if (error instanceof DialogInterrupt) throw error; });
      }
    };
    await visit(this.main(), false);
    const complete = out.matches.filter((match) => match.score > 0);
    out.matches = (complete.length ? complete : out.matches).sort((a, b) => b.score - a.score).slice(0, 20);
    return out;
  }

  async pageText() {
    const parts = [];
    let head, frames = 0;
    const visit = async (doc) => {
      const page = await this.call(doc, "getPageText");
      head ??= page;
      if (page !== head && page.text) parts.push(`--- Frame ${shortUrl(page.url)} ---`);
      if (page.text) parts.push(page.text);
      for (const id of page.frames) {
        if (++frames > MAX_FRAMES) return;
        const child = await this.childDocument(doc, id);
        if (child) await visit(child).catch((error) => { if (error instanceof DialogInterrupt) throw error; });
      }
    };
    await visit(this.main());
    return { ...head, text: parts.join("\n") };
  }

  /** "editable", "none" or "unknown": where inserted text would go. */
  async focused() {
    let doc = this.main();
    for (let level = 0; level < 8; level++) {
      const target = await this.call(doc, "focusTarget");
      if (target.kind !== "frame") return target.kind;
      doc = await this.childDocument(doc, target.id);
      if (!doc) return "unknown";
    }
    return "unknown";
  }

  // ── Settling and reporting ────────────────────────────────────────────────
  busy(since) {
    let count = 0;
    for (const request of this.requests.values()) if (request.at >= since && REQUEST_TYPES.has(request.type)) count++;
    return count;
  }

  /** Bounded wait for a readable document. Returns its last ready state. */
  async ready(timeout, wanted = "interactive") {
    const deadline = Date.now() + timeout;
    let state = "loading";
    for (;;) {
      if (this.dialog) throw new DialogInterrupt(this.dialog, true);
      if (!this.pending) {
        try {
          state = await this.run(this.main(), "document.readyState");
          if (state === "complete" || (wanted === "interactive" && state === "interactive")) return state;
        } catch (error) { if (!RETRY.test(error.message)) throw error; }
      }
      if (Date.now() >= deadline) return state;
      await this.controller.pause(50);
    }
  }

  /**
   * Wait until the visible rows stop changing and the requests started since
   * `since` have ended. Always bounded: `settled` says whether that happened.
   */
  async settle(since, { limit = SETTLE_MS } = {}) {
    const started = Date.now();
    let bound = started + limit, current = null, last = null, changed = 0, commit = -1, loading = true;
    await this.controller.pause(50);
    for (;;) {
      if (this.dialog) return { view: current, settled: false, dialog: true };
      if (this.closed) throw new BrowserOperationError("tab_closed", "The tab is closed.");
      let requests = 0;
      if (this.pending) bound = Math.max(bound, started + NAVIGATION_MS);
      else {
        try {
          const view = await this.collect({ filter: "compact" });
          loading = view.page.state === "loading";
          current = view;
          if (loading) bound = Math.max(bound, started + NAVIGATION_MS);
          else {
            const now = Date.now();
            if (commit !== this.commits) {
              // A new document gets its own bounded time, measured from here.
              if (commit !== -1 || bound > started + limit) bound = now + limit;
              commit = this.commits;
            }
            const text = view.page.url + view.page.view.join() + view.rows.map(line).join("\n");
            if (text !== last) { last = text; changed = now; }
            requests = this.busy(since);
            // A page renders a response after it arrives, so quiet starts there.
            if (!requests && now - Math.max(changed, this.answered) >= QUIET_MS) return { view, settled: true };
          }
        } catch (error) {
          if (error instanceof DialogInterrupt) continue;
          if (!RETRY.test(error.message)) throw error;
        }
      }
      if (Date.now() >= bound) return { view: current, settled: false, requests, loading: this.pending || loading };
      await this.controller.pause(75);
    }
  }

  /** Tabs, downloads and dialogs that appeared since the last report. */
  async takeNotices() {
    const notices = [];
    for (const notice of this.notices.splice(0)) notices.push(typeof notice === "string" ? notice : await notice());
    return notices.filter(Boolean);
  }

  describeChanges(before, observed, session) {
    const { view } = observed;
    const seen = this.seen.get(session);
    this.seen.set(session, { commits: this.commits, rows: view.rows });
    const full = () => renderCompact(view);
    if (!before || before.commits !== this.commits) return full();
    const parts = [];
    const render = ({ added, changed, removed }, scrolled) => {
      const lines = [...changed.map((row) => "~ " + line(row).trim()), ...added.map((row) => "+ " + line(row).trim()),
        ...(scrolled ? [] : removed.map((row) => "- " + row.text))];
      const kept = [];
      let used = 0;
      for (const item of lines) { if (used + item.length > 2500) break; kept.push(item); used += item.length + 1; }
      if (kept.length < lines.length) kept.push(`… ${lines.length - kept.length} more changes. Read them with read_page filter:"compact".`);
      return kept;
    };
    // The page may have changed on its own since this agent last looked.
    if (seen && seen.commits === this.commits && seen.rows !== before.rows) {
      const lines = render(difference(seen.rows, before.rows), false);
      if (lines.length) parts.push("Changed before this action:", ...lines);
    }
    const [, height, y, extent] = view.page.view;
    const scrolled = y !== before.page.view[2] || view.page.view[4] !== before.page.view[4];
    const change = difference(before.rows, view.rows);
    const amount = change.added.length + change.changed.length;
    if (amount > 12 && amount > view.rows.length * 0.6) return [...parts, full()].join("\n");
    if (scrolled) parts.push(`Scrolled: y=${y}/${extent}, height ${height}.`);
    const lines = render(change, scrolled);
    const focus = view.rows.find((row) => row.ref && row.text !== unfocused(row.text));
    const moved = focus && !change.added.includes(focus) && !before.rows.some((row) => row.ref === focus.ref && row.text !== unfocused(row.text));
    if (moved) parts.push(`Focus: ${unfocused(line(focus).trim())}`);
    if (lines.length) parts.push(scrolled ? "New in view:" : "Changed:", ...lines);
    else if (!scrolled) parts.push(moved ? "No other visible change." : "No visible change in the viewport.");
    return parts.join("\n");
  }

  /**
   * Run one action and report its effect in the same call.
   * `run` returns the receipt. Once it has returned the action is dispatched:
   * a failed read must never make it look retryable.
   */
  async act(run, { observe = "changes", session = "", limit, resume = false } = {}) {
    if (this.dialog && !resume) throw new DialogInterrupt(this.dialog, false);
    // Answering a dialog continues the action that opened it.
    let before = resume ? this.suspended : null;
    if (observe === "changes" && !resume) {
      try {
        const view = await this.controller.within(1500, () => this.collect({ filter: "compact" }));
        before = { rows: view.rows, page: view.page, commits: this.commits, url: view.page.url };
      } catch (error) {
        if (error instanceof DialogInterrupt) throw error;
        if (this.controller.cancelled()) throw error;
      }
    }
    const since = Date.now(), commits = resume && before ? before.commits : this.commits;
    let receipt;
    try { receipt = await run(); }
    catch (error) {
      if (!(error instanceof DialogInterrupt) || !error.dispatched) throw error;
      receipt = "Action dispatched.";
    }
    const result = { receipt, text: "", state: { settled: null } };
    const parts = [];
    let observed = null;
    if (observe !== "none") {
      try {
        observed = await this.controller.within(Math.max(limit || 0, NAVIGATION_MS) + 5000, () => this.settle(since, { limit }));
        if (this.commits !== commits && !observed.dialog) {
          const { url, title } = observed.view?.page || {};
          if (url) parts.push(`Page: ${shortUrl(url)}${title ? " " + JSON.stringify(title.slice(0, 120)) : ""}`);
        } else if (before && observed.view && observed.view.page.url !== before.url) parts.push(`Address: ${shortUrl(observed.view.page.url)}`);
      } catch {
        parts.push(this.controller.intByTarget.has(this.sess.targetId)
          ? "Observation unavailable. Inspect the same tab before any further action. Do not repeat this action."
          : "The tab is closed.");
      }
      if (observed?.view && !observed.dialog) {
        parts.push(observe === "changes" ? this.describeChanges(before, observed, session) : renderCompact(observed.view));
        if (observe === "compact") this.seen.set(session, { commits: this.commits, rows: observed.view.rows });
      } else if (observed && !observed.view && !observed.dialog) {
        parts.push("Observation unavailable. Inspect the same tab before any further action. Do not repeat this action.");
      }
      if (observed && !observed.settled && !observed.dialog) {
        parts.push(`The page is still changing (${observed.loading ? "a document is loading" : observed.requests ? observed.requests + " requests pending" : "content keeps updating"}). Read it again before you conclude or repeat anything.`);
      }
      result.state.settled = Boolean(observed?.settled);
    }
    const notices = await this.takeNotices().catch(() => []);
    this.suspended = this.dialog ? before : null;
    if (this.dialog) { notices.push(dialogText(this.dialog)); result.state.dialog = dialogState(this.dialog); }
    result.state.navigated = this.commits !== commits;
    result.text = [...parts.slice(0, 1).filter((part) => /^(Page|Address): /.test(part)), ...notices, ...parts.filter((part, index) => index || !/^(Page|Address): /.test(part))].join("\n");
    return result;
  }
}
