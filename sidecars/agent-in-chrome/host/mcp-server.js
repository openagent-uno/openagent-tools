#!/usr/bin/env node
//
// MCP server: OpenAgent in Chrome.
//
// Drives a dedicated Chrome/Chromium/Brave/Edge browser purely over the Chrome
// DevTools Protocol (CDP). There is no browser extension, no native-messaging
// host, and no HTTP bridge — one WebSocket to the browser, flattened sessions
// per tab. The browser launches lazily on the first browser tool call (never at
// server startup) into an isolated, persistent profile so logins survive across
// runs.
//
// The pool spawns ONE instance of this server, shared by every OpenAgent
// session, so there is no multi-process broker to coordinate.

import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { z } from "zod";
import os from "node:os";
import fs from "node:fs";
import path from "node:path";
import { AsyncLocalStorage } from "node:async_hooks";
import { randomInt, randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";

import { CDPConnection } from "./cdp.js";
import {
  ensureBrowser, VIEWPORT, CDP_PORT,
  closeDedicatedBrowser, getProfileWsEndpoint,
  profileDir,
  installExtension, removeManagedExtension, listManagedExtensions, getBrowserVersion,
} from "./browser.js";
import { BrowserOperationError, DialogInterrupt, PageView, dialogState, dialogText, renderCompact, renderDocument, shortUrl } from "./page-view.js";
import { navigationTarget } from "./navigation.js";
import { SessionTabs } from "./session-tabs.js";
import { keyEvents, parseKeys, parseModifiers } from "./keys.js";
import { AdvancedBrowser, configuredBrowserSlots, jsonToZod } from "./browser-advanced.js";

const MAX_BUFFER = 1000;
const invocation = new AsyncLocalStorage();

function log(...a) {
  process.stderr.write("[agent-in-chrome] " + a.join(" ") + "\n");
}

function unavailableSupervisedBrowser() {
  return new BrowserOperationError("configured_browser_unavailable", "Exact verified profile endpoint is unavailable.");
}

// ───────────────────────────────────────────────────────────────────────────
// Browser controller — owns the CDP connection, tabs, and per-tab buffers.
// ───────────────────────────────────────────────────────────────────────────
class BrowserController {
  constructor(slot = { id: "dedicated" }) {
    this.slot = slot;
    this.supervised = slot.external || process.env.OPENAGENT_BROWSER_EXTERNAL === "1";
    this.humanControl = null;
    this.advanced = null;
    this.cdp = null;
    this.ownsBrowser = false;
    this.browserPid = null;
    this._ensuring = null;

    // Old calls can outlive an MCP process. Allocate opaque safe integers
    // from a fresh range for each controller so old IDs cannot predictably
    // alias tabs in a replacement process or a different profile slot.
    this.nextTabId = randomInt(2 ** 40, 2 ** 48);
    this.intByTarget = new Map(); // targetId -> int
    this.targetById = new Map(); // int -> targetId
    this.sessions = new Map(); // targetId -> { sessionId, view, ... }
    this.attaching = new Map();
    this.documents = new Map(); // ref prefix -> document, see page-view.js
    this.viewports = new Map(); // targetId -> size set by resize_window
    this.queues = new Map(); // targetId -> last queued action
    this.uploads = new Map(); // targetId -> directories of attached files
    this.owners = new SessionTabs();
    this.console = new Map(); // targetId -> [msg]
    this.network = new Map(); // targetId -> [req]
    this.screenshots = new Map(); // imageId -> base64
  }

  // Lazy: launch/connect on first use; concurrent callers await one promise.
  async ensure(onProgress) {
    if (this.humanControl) throw new Error("human_control_active: automation is paused for human control");
    if (this._ensuring) return this._ensuring;
    if (this.cdp?.isOpen) return;
    this.cdp?.close();
    this._ensuring = (async () => {
      const launched = this.supervised
        ? { wsUrl: await getProfileWsEndpoint(this.slot.profile_dir ?? profileDir(), this.slot.cdp_port ?? CDP_PORT),
            ownsBrowser: false, pid: null }
        : await ensureBrowser({ onProgress });
      const { wsUrl, ownsBrowser, pid } = launched;
      if (!wsUrl) {
        throw unavailableSupervisedBrowser();
      }
      const cdp = new CDPConnection(wsUrl);
      try {
        await cdp.connect();
        cdp.onClose(() => {
          if (this.cdp !== cdp) return;
          log("browser CDP connection closed");
          this.cdp = null;
          for (const sess of this.sessions.values()) sess.dispose();
          this.sessions.clear();
        });
        this.cdp = cdp;
        this.ownsBrowser = ownsBrowser;
        this.browserPid = pid;
        await cdp.send("Target.setDiscoverTargets", { discover: true });
        cdp.on("Target.targetCreated", (p) => this._onTargetCreated(p.targetInfo));
        cdp.on("Target.targetDestroyed", (p) => this._onTargetDestroyed(p.targetId));
        // Drop detached sessions so the next call can attach the same target.
        cdp.on("Target.detachedFromTarget", (p) => {
          for (const [tid, s] of this.sessions) {
            if (s.sessionId === p.sessionId) {
              s.dispose?.();
              this.sessions.delete(tid);
            }
          }
        });
        await this.syncTargets();
      } catch (error) {
        const transportLost = !cdp.isOpen;
        cdp.close();
        if (this.supervised && transportLost) throw unavailableSupervisedBrowser();
        throw error;
      }
      log("controller ready");
    })();
    try {
      await this._ensuring;
    } finally {
      this._ensuring = null;
    }
  }

  _isPage(info) {
    return info && info.type === "page" && !String(info.url || "").startsWith("devtools://");
  }

  _intForTarget(targetId) {
    let n = this.intByTarget.get(targetId);
    if (n === undefined) {
      n = this.nextTabId++;
      this.intByTarget.set(targetId, n);
      this.targetById.set(n, targetId);
    }
    return n;
  }

  _onTargetCreated(info) {
    if (!this._isPage(info)) return;
    const tabId = this._intForTarget(info.targetId);
    this.owners.inherit(info.openerId, info.targetId);
    // Tell the agent whose action opened this tab, in the result of that action.
    this.sessions.get(info.openerId)?.view.notices.push(async () => {
      const { targetInfo } = await this.cdp.send("Target.getTargetInfo", { targetId: info.targetId });
      return `Opened tab ${tabId}: ${shortUrl(targetInfo.url) || "about:blank"}${targetInfo.title ? " " + JSON.stringify(targetInfo.title.slice(0, 120)) : ""}. This tab is unchanged; use the new tabId to continue there.`;
    });
  }

  _onTargetDestroyed(targetId) {
    const n = this.intByTarget.get(targetId);
    if (n !== undefined) {
      this.targetById.delete(n);
      this.intByTarget.delete(targetId);
    }
    this.sessions.get(targetId)?.dispose?.();
    this.sessions.delete(targetId);
    this.console.delete(targetId);
    this.network.delete(targetId);
    this.viewports.delete(targetId);
    this.owners.release(targetId);
    this.releaseUploads(targetId);
  }

  async syncTargets() {
    const cdp = this.cdp;
    if (!cdp) {
      if (this.supervised) throw unavailableSupervisedBrowser();
      throw new Error("Browser CDP connection is not open");
    }
    const { targetInfos } = await cdp.send("Target.getTargets").catch((error) => {
      if (this.supervised && !cdp.isOpen) throw unavailableSupervisedBrowser();
      throw error;
    });
    const alivePages = new Set();
    for (const info of targetInfos) {
      if (this._isPage(info)) {
        alivePages.add(info.targetId);
        this._intForTarget(info.targetId);
      }
    }
    // Prune ints whose targets are gone.
    for (const tid of [...this.intByTarget.keys()]) {
      if (!alivePages.has(tid)) this._onTargetDestroyed(tid);
    }
    return targetInfos;
  }

  async listTabs() {
    const infos = await this.syncTargets();
    const byId = new Map(infos.map((i) => [i.targetId, i]));
    const tabs = [];
    for (const [tid, n] of this.intByTarget) {
      const info = byId.get(tid);
      if (this.owners.foreign(tid, this.session())) continue;
      if (info) tabs.push({ tabId: n, title: info.title || "Untitled", url: info.url || "" });
    }
    tabs.sort((a, b) => a.tabId - b.tabId);
    return tabs;
  }

  targetForTab(tabId) {
    return this.targetById.get(Number(tabId)) || null;
  }

  async ensureAttached(tabId) {
    let tid = this.targetForTab(tabId);
    if (!tid) {
      await this.syncTargets();
      tid = this.targetForTab(tabId);
      if (!tid) {
        throw new BrowserOperationError("tab_not_found", "Exact tab is unavailable; call tabs_context_mcp again.");
      }
    }
    if (this.attaching.has(tid)) return this.attaching.get(tid);
    let sess = this.sessions.get(tid);
    if (sess && sess.sessionId) return sess;
    const connection = this.cdp;
    const attaching = this.attachTarget(tid, connection);
    this.attaching.set(tid, attaching);
    try { return await attaching; }
    finally { if (this.attaching.get(tid) === attaching) this.attaching.delete(tid); }
  }

  async attachTarget(tid, connection) {
    const { sessionId } = await connection.send("Target.attachToTarget", { targetId: tid, flatten: true });
    if (this.cdp !== connection || !this.intByTarget.has(tid)) throw new Error("Browser target changed while attaching");
    const listeners = [];
    const sess = { sessionId, targetId: tid, connection, document: null,
      dispose: () => { for (const off of listeners.splice(0)) off(); sess.view.dispose(); } };
    const view = sess.view = new PageView(this, sess);
    this.sessions.set(tid, sess);
    const on = (method, handler) => listeners.push(connection.on(method, handler, sessionId));
    try {
      // Console and requests survive across navigations, capped.
      const push = (store, entry) => {
        const entries = store.get(tid) || [];
        entries.push(entry);
        if (entries.length > MAX_BUFFER) entries.splice(0, entries.length - MAX_BUFFER);
        store.set(tid, entries);
      };
      on("Runtime.consoleAPICalled", (p) => {
        const text = (p.args || []).map((a) => (a.value !== undefined ? a.value : a.description) ?? "").join(" ");
        push(this.console, { level: p.type || "log", text, url: p.stackTrace?.callFrames?.[0]?.url || "", timestamp: Date.now() });
      });
      on("Log.entryAdded", ({ entry }) => {
        if (entry) push(this.console, { level: entry.level || "info", text: entry.text || "", url: entry.url || "", timestamp: Date.now() });
      });
      on("Network.requestWillBeSent", (p) => {
        if (p.request) push(this.network, { url: p.request.url, method: p.request.method, status: 0, type: p.type || "Other", loaderId: p.loaderId, timestamp: Date.now() });
      });
      on("Network.responseReceived", (p) => {
        if (!p.response) return;
        if (p.type === "Document" && p.frameId === sess.mainFrame) sess.document = { loaderId: p.loaderId, status: p.response.status };
        push(this.network, { url: p.response.url, method: "", status: p.response.status, statusText: p.response.statusText, type: p.type || "Other", mimeType: p.response.mimeType, loaderId: p.loaderId, timestamp: Date.now() });
      });
      // Do not observe a previous document while a main-frame navigation is
      // still waiting for its response. A child frame never changes this flag.
      on("Page.frameStartedLoading", ({ frameId }) => { if (frameId === sess.mainFrame) view.pending = true; });
      on("Page.frameStoppedLoading", ({ frameId }) => { if (frameId === sess.mainFrame) view.pending = false; });
      on("Page.navigatedWithinDocument", ({ frameId }) => {
        if (frameId === sess.mainFrame) { view.pending = false; view.moves++; }
      });
      on("Page.frameNavigated", ({ frame }) => {
        if (!frame || frame.parentId) return;
        sess.mainFrame = frame.id;
        sess.loaderId = frame.loaderId;
        sess.unreachable = frame.unreachableUrl;
        view.pending = false;
        view.commits++;
        // Keep only the requests that produced the new document.
        this.network.set(tid, (this.network.get(tid) || []).filter((entry) => entry.loaderId === frame.loaderId));
      });
      listeners.push(view.listen(sessionId));

      const { frameTree } = await connection.send("Page.getFrameTree", {}, sessionId);
      sess.mainFrame = frameTree.frame.id;
      sess.loaderId = frameTree.frame.loaderId;
      const viewport = this.viewports.get(tid) || VIEWPORT;
      await Promise.all([
        view.enable(sessionId),
        connection.send("Log.enable", {}, sessionId).catch(() => {}),
        connection.send("Emulation.setDeviceMetricsOverride", { width: viewport.width, height: viewport.height, deviceScaleFactor: 1, mobile: false }, sessionId).catch(() => {}),
        // The page behaves as the focused, visible page: frames and timers run
        // at full rate and pointer input is not held. The tab and its window
        // stay where they are, so nothing on the person's screen changes.
        connection.send("Emulation.setFocusEmulationEnabled", { enabled: true }, sessionId).catch(() => {}),
      ]);
      if (this.cdp !== connection || this.sessions.get(tid) !== sess) throw new Error("Browser target detached while attaching");
      return sess;
    } catch (error) {
      sess.dispose();
      if (this.sessions.get(tid) === sess) this.sessions.delete(tid);
      throw error;
    }
  }

  /**
   * Send one command to a tab, or to a frame session of it (`sid`). A page
   * paused by a dialog answers nothing, so this never waits for one.
   */
  async send(method, params, sess, { signal = invocation.getStore()?.signal, sid } = {}) {
    signal?.throwIfAborted();
    const release = (method === "Input.dispatchKeyEvent" && params.type === "keyUp") || (method === "Input.dispatchMouseEvent" && params.type === "mouseReleased");
    if (this.humanControl && !release) throw new Error("human_control_active: automation is paused for human control");
    if (!this.cdp || (sess && (sess.connection !== this.cdp || this.sessions.get(sess.targetId) !== sess))) {
      throw new Error("Browser target session is no longer attached");
    }
    const view = sess?.view;
    if (view?.dialog && !release) throw new DialogInterrupt(view.dialog, false);
    const pending = this.cdp.send(method, params, sid ?? sess?.sessionId, { signal });
    if (!view) return pending;
    if (view.dialog) { pending.catch(() => {}); return undefined; }
    return view.untilDialog(pending);
  }

  /** Where files can be handed to this browser: a confined one sees only its profile. */
  exchangeDirectory() { return typeof this.cdp?.wsUrl === "object" ? profileDir() : os.tmpdir(); }
  keepUntilClosed(sess, directory) {
    const files = this.uploads.get(sess.targetId) || [];
    this.uploads.set(sess.targetId, [...files, directory]);
  }
  releaseUploads(targetId) {
    for (const directory of this.uploads.get(targetId) || []) fs.rmSync(directory, { recursive: true, force: true });
    this.uploads.delete(targetId);
  }

  session() { return invocation.getStore()?.session ?? ""; }
  pause(ms) { return sleep(ms); }
  cancelled() { return Boolean(invocation.getStore()?.signal?.aborted); }
  /** Run with a deadline in addition to the caller's own cancellation. */
  within(ms, operation) {
    const store = invocation.getStore() || {};
    const deadline = AbortSignal.timeout(ms);
    return invocation.run({ ...store, signal: store.signal ? AbortSignal.any([store.signal, deadline]) : deadline }, operation);
  }

  /** One action at a time per tab: parallel calls must not interleave input. */
  async exclusive(tid, operation) {
    const previous = this.queues.get(tid) ?? Promise.resolve();
    let done;
    const turn = new Promise((resolve) => { done = resolve; });
    const last = previous.then(() => turn);
    this.queues.set(tid, last);
    void last.then(() => { if (this.queues.get(tid) === last) this.queues.delete(tid); });
    const signal = invocation.getStore()?.signal;
    let cancel;
    try {
      await Promise.race([previous, new Promise((resolve, reject) => {
        cancel = () => reject(signal.reason);
        signal?.addEventListener("abort", cancel, { once: true });
      })]);
      return await operation();
    } finally {
      signal?.removeEventListener("abort", cancel);
      done();
    }
  }

  async evaluate(sess, expression, { returnByValue = true, awaitPromise = true, userGesture = false } = {}) {
    return this.send("Runtime.evaluate", { expression, returnByValue, awaitPromise, userGesture }, sess);
  }

  async screenshot(sess) {
    const shoot = (quality) => this.send("Page.captureScreenshot", {
      format: "jpeg", quality, optimizeForSpeed: true, captureBeyondViewport: false,
    }, sess);
    let { data } = await shoot(55);
    if (data.length > 500000) ({ data } = await shoot(30));
    const imageId = `screenshot_${randomUUID()}`;
    this.screenshots.set(imageId, { data, session: this.session() });
    // The oldest go first, but one session cannot push out another's.
    const keys = [...this.screenshots].filter(([, image]) => image.session === this.session()).map(([id]) => id);
    while (keys.length > 10) this.screenshots.delete(keys.shift());
    return { base64: data, imageId };
  }

  // Tear down the owned browser and relaunch it — used to apply an extension
  // change (extensions only load at launch).
  async relaunch() {
    await closeDedicatedBrowser(this.cdp, {
      ownsBrowser: this.ownsBrowser,
      browserPid: this.browserPid,
      port: CDP_PORT,
    });
    this.cdp = null;
    this.ownsBrowser = false;
    this.browserPid = null;
    this.sessions.clear();
    this.console.clear();
    this.network.clear();
    this.intByTarget.clear();
    this.targetById.clear();
    await this.ensure();
  }

  async shutdown() {
    for (const targetId of [...this.uploads.keys()]) this.releaseUploads(targetId);
    await this.advanced?.close();
    if (this.supervised) { this.cdp?.close(); this.cdp = null; return; }
    await closeDedicatedBrowser(this.cdp, {
      ownsBrowser: this.ownsBrowser,
      browserPid: this.browserPid,
      port: CDP_PORT,
    });
    this.cdp = null;
    this.ownsBrowser = false;
    this.browserPid = null;
  }
}

const browserSlots = configuredBrowserSlots();
const controller = new BrowserController(browserSlots[0]);
const controllers = new Map([["dedicated", controller]]);
const advancedDefinitions = JSON.parse(fs.readFileSync(new URL("./browser-advanced-tools.json", import.meta.url), "utf8"));
const advancedToolNames = new Set(advancedDefinitions.map((definition) => definition.name));
function advancedFor(browserId = "dedicated") {
  const slot = browserSlots.find((item) => item.id === browserId);
  if (!slot) throw new Error("browser_not_configured: select an exact browser_id from browser_capabilities");
  let owner = controllers.get(browserId);
  if (!owner) { owner = new BrowserController(slot); controllers.set(browserId, owner); }
  if (!owner.advanced) owner.advanced = new AdvancedBrowser(owner, slot);
  return owner.advanced;
}
async function callAdvanced(name, args, extra) {
  if (name === "browser_capabilities") {
    const selected = args.browser_id ? [advancedFor(args.browser_id)] : browserSlots.map((slot) => advancedFor(slot.id));
    return { browsers: selected.map((browser) => ({ label: browser.slot.label, ...browser.support() })) };
  }
  if (name === "browser_control" && args.action === "inventory" && args.browser_id === undefined) {
    const inventories = await Promise.all(browserSlots.map((slot) => advancedFor(slot.id).control({ ...args, browser_id: slot.id }, extra.signal, extra._meta)));
    return { ...inventories[0], browsers: inventories.map((item) => item.browser), pending_decisions: inventories.flatMap((item) => item.pending_decisions) };
  }
  const browser = advancedFor(args.browser_id);
  switch (name) {
    case "browser_control": return browser.control(args, extra.signal, extra._meta);
    case "browser_frames": {
      const record = await browser.page(args.tabId, extra.signal);
      const frames = await Promise.all(record.page.frames().map(async (frame) => {
        const current = browser.frameRecord(frame, record);
        const parent = frame.parentFrame();
        return { frame_ref: current.frame_ref, document_id: current.document_id,
          parent_ref: parent ? browser.frameRecord(parent, record).frame_ref : null, url: frame.url() || await browser.bounded(record, () => frame.evaluate(() => location.href), extra.signal), name: frame.name() };
      }));
      return { browser_id: browser.slot.id, tabId: args.tabId, frames };
    }
    case "browser_locate": return browser.locate(args, extra.signal);
    case "browser_action": return browser.action(args, extra.signal);
    case "browser_upload": return browser.upload(args, extra.signal);
    case "browser_downloads": return browser.download(args, extra.signal);
    case "browser_file_chooser": return browser.chooser(args, extra.signal);
    case "browser_permissions": return browser.permissions(args, extra.signal, extra._meta);
  }
}

// ── CDP input helpers ──────────────────────────────────────────────────────
function sleep(ms) { return delay(ms, undefined, { signal: invocation.getStore()?.signal }); }

async function dispatchMouse(sess, type, x, y, opts = {}, requestOptions) {
  await controller.send("Input.dispatchMouseEvent", {
    type, x, y,
    button: opts.button || "left",
    buttons: opts.buttons || 0,
    clickCount: opts.clickCount || (type === "mousePressed" || type === "mouseReleased" ? 1 : 0),
    modifiers: opts.modifiers || 0,
  }, sess, requestOptions);
}

async function mouseClick(sess, x, y, opts = {}) {
  const button = opts.button || "left";
  const clickCount = opts.clickCount || 1;
  const modifiers = opts.modifiers || 0;
  const buttons = button === "right" ? 2 : 1;
  // Attaching makes the page behave as visible. A browser without that support
  // can hold a mouse move for seconds in a hidden tab; a real CDP press and
  // release carry their own coordinates and do not need the move.
  const hidden = opts.hidden ?? (await controller.evaluate(sess, "document.hidden")).result?.value;
  if (!hidden) {
    await dispatchMouse(sess, "mouseMoved", x, y, { modifiers });
    await sleep(30);
    if (opts.ref) {
      // A hover may have moved or replaced the original target. A small lift
      // effect is still the same target; press where it is now.
      const current = await sess.view.point(opts.ref).catch((error) => { if (error instanceof DialogInterrupt) throw error; return null; });
      if (!current || Math.abs(current.x - x) > 8 || Math.abs(current.y - y) > 8) return null;
      ({ x, y } = current);
    }
  }
  try {
    await dispatchMouse(sess, "mousePressed", x, y, { button, clickCount, modifiers, buttons });
    await sleep(30);
  }
  finally {
    await dispatchMouse(sess, "mouseReleased", x, y, { button, clickCount, modifiers, buttons: 0 }, { signal: null });
  }
  return [x, y];
}

// Drag with mouse events. When the page starts a native drag and drop,
// Chromium hands it over here instead of starting one on the person's desktop.
async function mouseDrag(sess, [sx, sy], [ex, ey], modifiers) {
  let data;
  const off = sess.connection.on("Input.dragIntercepted", (event) => { data = event.data; }, sess.sessionId);
  const intercept = (enabled, options) => controller.send("Input.setInterceptDrags", { enabled }, sess, options).catch(() => {});
  const drag = (type, x, y) => controller.send("Input.dispatchDragEvent", { type, x, y, data, modifiers }, sess);
  await intercept(true);
  let entered = false;
  try {
    await dispatchMouse(sess, "mouseMoved", sx, sy, { modifiers });
    await sleep(30);
    try {
      await dispatchMouse(sess, "mousePressed", sx, sy, { button: "left", modifiers, buttons: 1, clickCount: 1 });
      for (let i = 1; i <= 10; i++) {
        const x = sx + ((ex - sx) * i) / 10, y = sy + ((ey - sy) * i) / 10;
        if (data) {
          if (!entered) await drag("dragEnter", x, y);
          entered = true;
          await drag("dragOver", x, y);
        } else await dispatchMouse(sess, "mouseMoved", x, y, { modifiers, buttons: 1 });
        await sleep(16);
      }
      if (data) {
        if (!entered) await drag("dragEnter", ex, ey);
        await drag("dragOver", ex, ey);
        await drag("drop", ex, ey);
      }
    } finally {
      await dispatchMouse(sess, "mouseReleased", ex, ey, { button: "left", modifiers, buttons: 0, clickCount: 1 }, { signal: null });
    }
  } finally {
    off();
    await intercept(false, { signal: null });
  }
}

// ── Result helpers ──────────────────────────────────────────────────────────
const MAX_RESULT_CHARS = 40000;
function text(t) { return { content: [{ type: "text", text: t }] }; }
function toolError(t, code) { return { content: [{ type: "text", text: t }], isError: true, ...(code ? { structuredContent: { error: { code, message: t } } } : {}) }; }
function textImage(t, base64) {
  return { content: [{ type: "text", text: t }, { type: "image", data: base64, mimeType: "image/jpeg" }] };
}
function capped(value, advice) {
  return value.length <= MAX_RESULT_CHARS ? value : `${value.slice(0, MAX_RESULT_CHARS)}\n… truncated: ${MAX_RESULT_CHARS} of ${value.length} characters. ${advice}`;
}

/** Run an action once and return its receipt with what it changed. */
async function perform(sess, args, action, options = {}) {
  let refused;
  const report = await sess.view.act(async () => {
    const value = await action();
    if (typeof value === "string") return value;
    refused = value;
    // Nothing was dispatched, so there is nothing to observe.
    throw new NotDispatched();
  }, { observe: args.observe, session: controller.session(), ...options }).catch((error) => {
    if (refused && error instanceof NotDispatched) return null;
    throw error;
  });
  if (!report) return refused;
  const result = text([report.receipt, report.text].filter(Boolean).join("\n"));
  if (report.state.dialog) result.structuredContent = { dialog: report.state.dialog };
  if (args.screenshot && !report.state.dialog) {
    const { base64, imageId } = await controller.screenshot(sess);
    result.content[0].text += `\nScreenshot ID: ${imageId}`;
    result.content.push({ type: "image", data: base64, mimeType: "image/jpeg" });
  }
  return result;
}
class NotDispatched extends Error {}

// ───────────────────────────────────────────────────────────────────────────
// Tool implementations
// ───────────────────────────────────────────────────────────────────────────
const PASSIVE_ACTIONS = new Set(["screenshot", "zoom"]);

async function capture(sess, args) {
  const viewport = controller.viewports.get(sess.targetId) || VIEWPORT;
  if (args.action === "screenshot") {
    const { base64, imageId } = await controller.screenshot(sess);
    return textImage(`Captured screenshot (${viewport.width}x${viewport.height}, jpeg) - ID: ${imageId}`, base64);
  }
  if (!args.region || args.region.length !== 4) return toolError("region [x0,y0,x1,y1] is required for zoom");
  const x0 = Math.max(0, args.region[0]), y0 = Math.max(0, args.region[1]);
  const width = Math.min(viewport.width, args.region[2]) - x0, height = Math.min(viewport.height, args.region[3]) - y0;
  if (width < 1 || height < 1) return toolError(`The zoom region is outside the ${viewport.width}x${viewport.height} viewport.`);
  // Never return more pixels than one full screenshot.
  const scale = Math.min(2, Math.sqrt((VIEWPORT.width * VIEWPORT.height) / (width * height)));
  const { data } = await controller.send("Page.captureScreenshot", { format: "jpeg", quality: 80, clip: { x: x0, y: y0, width, height, scale } }, sess);
  return textImage(`Zoom region [${[x0, y0, x0 + width, y0 + height].join(", ")}]`, data);
}

async function computerAction(sess, args) {
  const { action } = args;
  const { view } = sess;
  let coordinate = args.coordinate;
  let hidden;
  if (args.ref && coordinate) return toolError("Use either ref or coordinate, not both.");
  if (args.ref && action !== "scroll_to") {
    const point = await view.point(args.ref);
    coordinate = [point.x, point.y];
    hidden = point.hidden;
  }
  const modifiers = parseModifiers(args.modifiers);

  switch (action) {
    case "left_click":
    case "right_click":
    case "double_click":
    case "triple_click": {
      if (!coordinate) return toolError(`coordinate (or ref) is required for ${action}`);
      const map = { left_click: {}, right_click: { button: "right" }, double_click: { clickCount: 2 }, triple_click: { clickCount: 3 } };
      const clicked = await mouseClick(sess, coordinate[0], coordinate[1], { ...map[action], modifiers, hidden, ref: args.ref });
      if (!clicked) return toolError("Target changed during hover. Refresh find/read_page in this tab.", "target_changed");
      return `${action.replace("_", " ")} at (${clicked[0]}, ${clicked[1]})`;
    }
    case "hover": {
      if (!coordinate) return toolError("coordinate is required for hover");
      await dispatchMouse(sess, "mouseMoved", coordinate[0], coordinate[1], { modifiers });
      return `Hovered at (${coordinate[0]}, ${coordinate[1]})`;
    }
    case "type": {
      if (!args.text) return toolError("text is required for type");
      const focus = await view.focused();
      await controller.send("Input.insertText", { text: args.text }, sess);
      return focus === "none" ? "Text sent, but no editable element has focus. Click a field first or use form_input." : "Text inserted.";
    }
    case "key": {
      if (!args.text) return toolError("text is required for key");
      const repeat = Math.min(args.repeat || 1, 100);
      const keys = parseKeys(args.text);
      for (let r = 0; r < repeat; r++) {
        for (const key of keys) {
          const { press, release } = keyEvents(key);
          try {
            for (const event of press) await controller.send("Input.dispatchKeyEvent", event, sess);
          } finally {
            for (const event of release) await controller.send("Input.dispatchKeyEvent", event, sess, { signal: null });
          }
          await sleep(20);
        }
      }
      return "Key input dispatched.";
    }
    case "scroll": {
      const viewport = controller.viewports.get(sess.targetId) || VIEWPORT;
      coordinate ??= [viewport.width / 2, viewport.height / 2];
      const dir = args.scroll_direction || "down";
      const amount = Math.min(args.scroll_amount || 3, 10);
      const deltaX = dir === "left" ? -amount * 100 : dir === "right" ? amount * 100 : 0;
      const deltaY = dir === "up" ? -amount * 100 : dir === "down" ? amount * 100 : 0;
      const route = await view.call(view.main(), "scrollBackground", ...coordinate, deltaX, deltaY, modifiers);
      if (route === "wheel") {
        await controller.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: coordinate[0], y: coordinate[1], deltaX, deltaY, modifiers }, sess);
      } else if (route !== "scrolled") {
        return toolError(route === "modifiers" ? "This browser cannot scroll with modifiers in a hidden tab." : "Scroll target unavailable.");
      }
      return `Scrolled ${dir} by ${amount} at (${coordinate[0]}, ${coordinate[1]})`;
    }
    case "scroll_to": {
      if (args.ref) {
        const { doc, id } = view.resolveRef(args.ref);
        if (!await view.call(doc, "scrollToElement", id)) throw view.gone(args.ref);
      } else if (coordinate) await controller.evaluate(sess, `window.scrollTo(${coordinate[0]}, ${coordinate[1]})`);
      else return toolError("coordinate or ref is required for scroll_to");
      return "Scrolled to target.";
    }
    case "wait": {
      const d = Math.min(args.duration ?? 1, 30);
      await sleep(d * 1000);
      return `Waited ${d}s`;
    }
    case "left_click_drag": {
      if (!args.start_coordinate || !coordinate) return toolError("start_coordinate and coordinate are required for left_click_drag");
      await mouseDrag(sess, args.start_coordinate, coordinate, modifiers);
      return `Dragged from (${args.start_coordinate.join(", ")}) to (${coordinate.join(", ")})`;
    }
    default:
      return toolError(`Unknown computer action: ${action}`);
  }
}

/** Close a tab the way a person does: a page with unsaved input may object. */
async function closeTab(targetId, tabId) {
  const gone = async (ms) => {
    for (const deadline = Date.now() + ms; controller.intByTarget.has(targetId) && Date.now() < deadline;) await sleep(20);
    return !controller.intByTarget.has(targetId);
  };
  const sess = await controller.within(5000, () => controller.ensureAttached(tabId)).catch(() => null);
  if (sess && !sess.view.dialog) {
    try {
      await controller.send("Page.close", {}, sess);
      for (let i = 0; i < 100 && !sess.view.dialog; i++) if (await gone(20)) return {};
    } catch (error) { if (await gone(200)) return {}; }
    if (sess.view.dialog) return { problem: `Tab ${tabId} is still open. ${dialogText(sess.view.dialog)}` };
  }
  const blocked = sess?.view.dialog;
  // It does not respond, or a dialog already blocks it.
  await controller.cdp.send("Target.closeTarget", { targetId });
  if (!await gone(3000)) return { problem: `Tab ${tabId} did not close.` };
  return blocked ? { note: ` (its open ${blocked.type} dialog was dismissed)` } : {};
}

/** Let a document that is still arriving become readable, without failing. */
async function readable(tabId) {
  const sess = await controller.ensureAttached(tabId);
  await sess.view.ready(3000);
  return sess;
}

async function navigateHistory(sess, direction) {
  const hist = await controller.send("Page.getNavigationHistory", {}, sess);
  const entry = hist.entries[hist.currentIndex + (direction === "back" ? -1 : 1)];
  if (!entry) return toolError(`Cannot go ${direction}: no ${direction} history. The tab stays at ${hist.entries[hist.currentIndex]?.url}.`, "no_history");
  await controller.send("Page.navigateToHistoryEntry", { entryId: entry.id }, sess);
  return { historyId: entry.id };
}

const tools = {
  async tabs_context_mcp(args) {
    let tabs = await controller.listTabs();
    if (tabs.length === 0 && args.createIfEmpty) {
      const { targetId } = await controller.cdp.send("Target.createTarget", { url: "about:blank", background: true });
      const deadline = Date.now() + 5000;
      do {
        tabs = await controller.listTabs();
        if (tabs.some(tab => controller.targetForTab(tab.tabId) === targetId)) break;
        await sleep(50);
      } while (Date.now() < deadline);
      if (!tabs.some(tab => controller.targetForTab(tab.tabId) === targetId))
        throw new Error("Browser page target did not become ready before the deadline");
      controller.owners.claim(targetId, controller.session(), true);
    }
    const hidden = controller.intByTarget.size - tabs.length;
    const others = hidden > 0 ? { otherSessionTabs: hidden } : {};
    if (tabs.length === 0) return text(`No tabs open${hidden > 0 ? ` for you (${hidden} belong to other sessions)` : ""}. Call again with createIfEmpty: true to open one.`);
    return text(JSON.stringify({ availableTabs: tabs, ...others }));
  },

  async tabs_create_mcp() {
    const { targetId } = await controller.cdp.send("Target.createTarget", { url: "about:blank", background: true });
    controller.owners.claim(targetId, controller.session(), true);
    return text(`Created new tab. Tab ID: ${controller._intForTarget(targetId)}`);
  },

  async tabs_close_mcp(args) {
    if ((args.tabId === undefined) === (args.scope === undefined)) return toolError('Give either tabId or scope:"session".');
    const infos = await controller.syncTargets();
    const wanted = args.tabId !== undefined ? [controller.targetForTab(args.tabId)] : controller.owners.opened(controller.session());
    if (wanted[0] === null) return toolError("Exact tab is unavailable; call tabs_context_mcp again.", "tab_not_found");
    const closed = [], open = [];
    // A browser without tabs quits: leave a blank one behind.
    const pages = infos.filter((info) => controller._isPage(info)).map((info) => info.targetId);
    if (pages.every((targetId) => wanted.includes(targetId))) {
      const { targetId } = await controller.cdp.send("Target.createTarget", { url: "about:blank", background: true });
      controller._intForTarget(targetId);
    }
    for (const targetId of wanted) {
      const tabId = controller.intByTarget.get(targetId);
      if (tabId === undefined) continue;
      const { problem, note = "" } = await closeTab(targetId, tabId);
      if (problem) open.push(problem); else closed.push(tabId + note);
    }
    const lines = [closed.length ? `Closed ${closed.length === 1 ? "tab" : "tabs"} ${closed.join(", ")}.` : open.length ? "" : "No tabs to close.", ...open].filter(Boolean);
    return open.length ? toolError(lines.join("\n"), "dialog_open") : text(lines.join("\n"));
  },

  async navigate(args) {
    const { url, tabId } = args;
    const sess = await controller.ensureAttached(tabId);
    const { view } = sess;
    const history = url === "back" || url === "forward";
    let target;
    if (!history) {
      const resolved = navigationTarget(url);
      if (resolved.error) return toolError(resolved.error);
      target = resolved.url;
    }
    const mode = args.observe || "changes";
    const place = async () => (await controller.cdp.send("Target.getTargetInfo", { targetId: sess.targetId })).targetInfo.url;
    let failure = null;
    const notes = [];
    const result = await perform(sess, { ...args, observe: mode === "none" ? "none" : "compact" }, async () => {
      const { commits, moves } = view;
      const started = Date.now();
      const reported = view.notices.length;
      sess.unreachable = undefined;
      let nav = {};
      if (history) {
        const moved = await navigateHistory(sess, url);
        if (moved.isError) return moved;
      } else {
        try { nav = await controller.send("Page.navigate", { url: target }, sess); }
        catch (error) {
          if (!/timed out/.test(error.message)) throw error;
          return toolError(`Navigation not finished: the server has not answered for ${Math.round((Date.now() - started) / 1000)} s. The tab stays at ${await place()}. Read the tab before you try again.`, "navigation_timeout");
        }
      }
      // A download or an empty answer leaves the old document in place.
      if (nav.isDownload || nav.errorText === "net::ERR_ABORTED") {
        await sleep(100);
        const download = nav.isDownload || view.notices.slice(reported).some((notice) => String(notice).startsWith("Download started"));
        return download ? `Navigation dispatched: the address is a download, not a page. The tab stays at ${await place()}.`
          : toolError(`Navigation dispatched, but no page was loaded (the server sent no content or the page cancelled it). The tab stays at ${await place()}. Check downloads and tab state before another action.`, "navigation_aborted");
      }
      if (nav.errorText) return toolError("Navigation failed: " + nav.errorText, "navigation_failed");
      // A history step or a fragment can finish without a new document.
      if (history || nav.loaderId) {
        const deadline = Date.now() + (history ? 5000 : 3000);
        while (view.commits === commits && !(history && view.moves !== moves) && Date.now() < deadline) {
          if (view.dialog) throw new DialogInterrupt(view.dialog, true);
          await sleep(25);
        }
      }
      let state = await view.ready(15000);
      // Without observe the caller expects a finished page, images included.
      if (state !== "loading" && mode !== "compact") state = await view.ready(5000, "complete");
      const seconds = ((Date.now() - started) / 1000).toFixed(1);
      if (state !== "complete") notes.push(state === "loading" ? `Page load not finished after ${seconds} s.` : `The document is ready; images or frames were still loading after ${seconds} s.`);
      const status = sess.document?.loaderId === sess.loaderId ? sess.document.status : 0;
      if (status >= 400) notes.push(`The server answered HTTP ${status}.`);
      if (sess.unreachable) failure = `Navigation failed: ${shortUrl(sess.unreachable)} could not be loaded.`;
      if (mode === "compact") return ["Navigation dispatched.", ...notes].join(" ");
      return [`Navigated to ${await place()}.`, ...notes].join(" ");
    });
    return failure ? toolError(failure, "navigation_failed") : result;
  },

  async computer(args) {
    const sess = await controller.ensureAttached(args.tabId);
    // CDP input and captures already target this session. Activating a tab
    // steals focus and adds a round trip, including for stale refs and waits.
    if (PASSIVE_ACTIONS.has(args.action)) return capture(sess, args);
    return perform(sess, args, () => computerAction(sess, args), args.action === "wait" ? { limit: 500 } : {});
  },

  async browser_dialog(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const { view } = sess;
    const { dialog } = view;
    if (args.action === "status") return { ...text(dialog ? dialogText(dialog) : "No dialog is open in this tab."), structuredContent: { dialog: dialog ? dialogState(dialog) : null } };
    if (!dialog) return toolError("No dialog is open in this tab.", "no_dialog");
    const accept = args.action === "accept";
    if (accept && dialog.type === "prompt" && args.text === undefined) return toolError(`The prompt needs text. Default: ${JSON.stringify(dialog.defaultPrompt || "")}.`, "text_required");
    dialog.answered = true;
    const answer = { accept, ...(accept && dialog.type === "prompt" ? { promptText: args.text } : {}) };
    try { await controller.cdp.send("Page.handleJavaScriptDialog", answer, dialog.sid); }
    catch (error) { dialog.answered = false; throw error; }
    for (let i = 0; view.dialog === dialog && i < 40; i++) await sleep(25);
    if (view.dialog === dialog) { view.dialog = null; dialog.closed(); }
    const receipt = `${dialog.type} ${accept ? "accepted" : "dismissed"}.`;
    return perform(sess, args, async () => receipt, { resume: true });
  },

  async read_page(args) {
    const sess = await readable(args.tabId);
    const compact = args.filter === "compact";
    const view = await sess.view.collect({ filter: args.filter || "all", depth: args.depth, ref: args.ref_id });
    if (!compact) return text(renderDocument(view, { maxChars: args.max_chars, offset: args.offset }));
    if (!args.ref_id) sess.view.seen.set(controller.session(), { commits: sess.view.commits, rows: view.rows });
    return text(renderCompact(view, args.max_chars));
  },

  async get_page_text(args) {
    const sess = await readable(args.tabId);
    const page = await sess.view.pageText();
    const offset = args.offset ?? 0;
    const end = Math.min(page.text.length, offset + (args.max_chars ?? 20000));
    const part = page.text.slice(offset, end);
    const note = offset || end < page.text.length
      ? `\n… characters ${offset}-${end} of ${page.text.length}.` + (end < page.text.length ? ` Continue with offset:${end}.` : "") : "";
    return text(`Title: ${page.title}\nURL: ${page.url}\nSource: <${page.sourceTag}>\n\n${part}${note}`);
  },

  async find(args) {
    const sess = await readable(args.tabId);
    const { total, matches } = await sess.view.find(args.query);
    if (matches.length === 0) return text(`No elements found matching "${args.query}". Words are matched literally, so try other words or read_page filter:"compact".`);
    let out = total ? `Found ${total} element(s) matching "${args.query}"${total > matches.length ? `, best ${matches.length} shown` : ""}:\n`
      : `No element has all the words of "${args.query}". Closest:\n`;
    for (const r of matches) out += `[${r.ref}] ${r.role} "${r.name}" at (${r.x}, ${r.y})${r.where ? " in a frame, use the ref" : ""}\n`;
    return text(out);
  },

  async form_input(args) {
    const sess = await controller.ensureAttached(args.tabId);
    return perform(sess, args, async () => {
      const { doc, id } = sess.view.resolveRef(args.ref);
      const result = await sess.view.call(doc, "setFormValue", id, args.value);
      if (result?.error === "gone") throw sess.view.gone(args.ref);
      return result?.error ? toolError(`Error: ${result.error}`) : "Form input dispatched.";
    });
  },

  async javascript_tool(args) {
    const sess = await controller.ensureAttached(args.tabId);
    let value;
    try {
      const res = await controller.evaluate(sess, args.text, { returnByValue: true, awaitPromise: true, userGesture: true });
      if (res.exceptionDetails) return toolError(`Error: ${res.exceptionDetails.exception?.description?.split("\n")[0] || res.exceptionDetails.text || JSON.stringify(res.exceptionDetails)}`);
      const val = res.result;
      value = !val || val.type === "undefined" ? "undefined" : val.value !== undefined ? JSON.stringify(val.value) : val.description || String(val);
    } catch (error) {
      if (!(error instanceof DialogInterrupt) || !error.dispatched) throw error;
      return { ...text(`The script is paused and its result is lost.\n${error.message}`), structuredContent: { dialog: error.details.dialog } };
    }
    const notices = await sess.view.takeNotices().catch(() => []);
    return text([capped(value, "Return a smaller value."), ...notices].join("\n"));
  },

  async read_console_messages(args) {
    const tid = controller.targetForTab(args.tabId);
    await controller.ensureAttached(args.tabId);
    let msgs = (controller.console.get(tid) || []).slice();
    if (args.onlyErrors) msgs = msgs.filter((m) => ["error", "exception", "severe"].includes((m.level || "").toLowerCase()));
    if (args.pattern) {
      let re; try { re = new RegExp(args.pattern, "i"); } catch { re = null; }
      msgs = msgs.filter((m) => (re ? re.test(m.text) || re.test(m.level) : m.text.includes(args.pattern)));
    }
    msgs = msgs.slice(-(args.limit || 100));
    if (args.clear) controller.console.set(tid, []);
    if (msgs.length === 0) return text("No console messages matching the criteria.");
    return text(capped(`Console messages (${msgs.length}):\n` + msgs.map((m) => `[${m.level}] ${m.text}${m.url ? ` (${m.url})` : ""}`).join("\n"), "Use pattern or a smaller limit."));
  },

  async read_network_requests(args) {
    await controller.ensureAttached(args.tabId);
    const tid = controller.targetForTab(args.tabId);
    let reqs = (controller.network.get(tid) || []).slice();
    if (args.urlPattern) reqs = reqs.filter((r) => r.url.includes(args.urlPattern));
    reqs = reqs.slice(-(args.limit || 100));
    if (args.clear) controller.network.set(tid, []);
    if (reqs.length === 0) return text("No network requests captured yet (they are recorded from the first tool call on a tab and reset by navigation).");
    return text(capped(`Network requests (${reqs.length}):\n` + reqs.map((r) => `${r.method || ""} ${r.url} ${r.status ? `→ ${r.status}` : "(pending)"}${r.mimeType ? ` [${r.mimeType}]` : ""}`.trim()).join("\n"), "Use urlPattern or a smaller limit."));
  },

  async resize_window(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const { width, height } = args;
    const { windowId } = await controller.send("Browser.getWindowForTarget", { targetId: sess.targetId }, sess).catch(() => ({}));
    // The window is shared: never resize it under another session's tabs.
    if (windowId !== undefined && !controller.owners.others(controller.session())) {
      // A maximized or minimized window refuses this. The page size below is
      // what tools use, so the window is only a convenience for a viewer.
      await controller.cdp.send("Browser.setWindowBounds", { windowId, bounds: { width, height } }).catch(() => {});
    }
    await controller.send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile: false }, sess);
    controller.viewports.set(sess.targetId, { width, height });
    return text(`Resized window to ${width}x${height}`);
  },

  async upload_image(args) {
    const image = controller.screenshots.get(args.imageId);
    if (!image || image.session !== controller.session()) return toolError(`Image ${args.imageId} not found. Take a screenshot first.`);
    if (!args.ref) return toolError("A file-input `ref` is required. Use read_page/find to get the file input's ref, then call upload_image with it.");
    const filename = args.filename ?? "screenshot.jpg";
    // The name becomes a path on this host: accept a plain name only.
    if (!/^[^\\/\0-\x1f:*?"<>|]{1,200}$/.test(filename) || /^\.+$/.test(filename)) {
      return toolError("filename must be a plain file name without a path.", "invalid_filename");
    }
    await controller.ensure();
    const sess = await controller.ensureAttached(args.tabId);
    const { doc, id } = sess.view.resolveRef(args.ref);
    const target = `window.__openagentChrome.resolve(${id})`;
    if (!await sess.view.run(doc, `${target}?.matches?.('input[type="file"]') ?? null`)) {
      return toolError(`Ref "${args.ref}" must point to an <input type="file"> element that is still on the page.`);
    }
    const { objectId } = await sess.view.run(doc, target, { returnByValue: false });
    const directory = fs.mkdtempSync(path.join(controller.exchangeDirectory(), "openagent-upload-"));
    // The page reads the file when it is submitted, which can be much later.
    controller.keepUntilClosed(sess, directory);
    const file = path.join(directory, filename);
    fs.writeFileSync(file, Buffer.from(image.data, "base64"), { mode: 0o600 });
    return perform(sess, args, async () => {
      await controller.send("DOM.setFileInputFiles", { files: [file], objectId }, sess, { sid: doc.sid });
      return `Uploaded ${filename} to ${args.ref}.`;
    });
  },

  async list_extensions() {
    const managed = listManagedExtensions();
    let out = "Browser extensions:\n  • [builtin] OpenAgent Tab Group — always on, not removable\n";
    if (managed.length === 0) out += "  (no agent-installed extensions yet)\n";
    for (const e of managed) out += `  • ${e.name} — id: ${e.id}\n`;
    out += "\nInstall one with install_extension using its Chrome Web Store ID (the 32-char id in the store URL).";
    return text(out);
  },

  async install_extension(args) {
    const pv = await getBrowserVersion().catch(() => null);
    const { id, dir, name } = await installExtension(args.source, pv);
    await controller.relaunch();
    return text(
      `Installed "${name}" (id: ${id}) and restarted the browser to load it.\n` +
      `Tab IDs changed — call tabs_context_mcp again before other actions.\n` +
      `If it needs a login or country/config (e.g. a VPN extension), open it and sign in once; ` +
      `the setting persists in the profile across restarts.`,
    );
  },

  async remove_extension(args) {
    const ok = removeManagedExtension(args.id);
    if (!ok) return text(`No agent-installed extension with id "${args.id}" (builtins can't be removed here).`);
    await controller.relaunch();
    return text(`Removed extension ${args.id} and restarted the browser. Call tabs_context_mcp again.`);
  },
};

// ───────────────────────────────────────────────────────────────────────────
// MCP wiring
// ───────────────────────────────────────────────────────────────────────────
const SERIAL_TOOLS = new Set(["navigate", "computer", "form_input", "upload_image"]);

const SESSION_META = "openagent/session";
const RESTARTS = new Set(["install_extension", "remove_extension"]);
const CHANGES = new Set(["navigate", "computer", "form_input", "upload_image", "javascript_tool", "resize_window", "browser_dialog", "browser_action", "browser_upload", "browser_file_chooser"]);

/** Refuse a tab of another session, and give a free tab to the session that changes it. */
function authorizeTab(name, args, session) {
  const target = advancedToolNames.has(name) && args.browser_id ? advancedFor(args.browser_id).controller : controller;
  target.owners.touch(session);
  if (RESTARTS.has(name) || (name === "browser_control" && args.action === "detach")) target.owners.checkAlone(session);
  const targetId = args.tabId === undefined ? null : target.targetForTab(args.tabId);
  if (!targetId) return;
  target.owners.check(targetId, session);
  const reads = (name === "computer" && (args.action === "wait" || PASSIVE_ACTIONS.has(args.action))) || (name === "browser_dialog" && args.action === "status");
  if (CHANGES.has(name) && !reads) target.owners.claim(targetId, session);
}

async function callTool(name, args, extra = {}) {
  const key = extra._meta?.[SESSION_META];
  const session = typeof key === "string" ? key.slice(0, 200) : "";
  return invocation.run({ signal: extra.signal, session }, async () => {
    try {
      extra.signal?.throwIfAborted();
      authorizeTab(name, args || {}, session);
      if (advancedToolNames.has(name)) {
        const run = () => callAdvanced(name, args || {}, extra);
        const { controller: owner } = advancedFor(args?.browser_id);
        const target = ["browser_action", "browser_upload", "browser_file_chooser"].includes(name) && args.action !== "wait" ? owner.targetForTab(args.tabId) : null;
        const result = await (target ? owner.exclusive(target, run) : run());
        if (name === "browser_downloads" && args?.action === "attach") {
          const { blob, download_id, bytes, filename } = result;
          const metadata = { download_id, bytes, filename };
          return {
            content: [
              { type: "text", text: JSON.stringify(metadata) },
              { type: "resource",
                resource: { uri: "urn:openagent:browser-download:" + metadata.download_id, mimeType: "application/octet-stream", blob },
                _meta: { "openagent/file-delivery": { filename: metadata.filename } } },
            ],
            structuredContent: metadata,
          };
        }
        // The first block stays plain JSON. Page text follows with real line breaks.
        const { observation, ...receipt } = result;
        return { content: [{ type: "text", text: JSON.stringify(receipt) }, ...(observation ? [{ type: "text", text: observation }] : [])], structuredContent: result };
      }
      if (controller.humanControl && name !== "list_extensions") throw new Error("human_control_active: automation is paused for human control");
      const handler = tools[name];
      if (!handler) return toolError(`Unknown tool: ${name}`);
      // Catalog inspection and deterministic upload validation do not need a
      // browser process. Keeping them lazy makes health/error probes bounded on
      // machines where no Chromium-family browser is installed.
      if (name !== "list_extensions" && name !== "upload_image") {
        await controller.ensure();
      }
      extra.signal?.throwIfAborted();
      const input = args || {};
      const target = controller.targetForTab(input.tabId);
      const parallel = !SERIAL_TOOLS.has(name) || (name === "computer" && (input.action === "wait" || PASSIVE_ACTIONS.has(input.action)));
      return await (target && !parallel ? controller.exclusive(target, () => handler(input)) : handler(input));
    } catch (err) {
      return { ...toolError(`Error: ${err.message}`), structuredContent: { error: { code: err.code || (err.name === "TimeoutError" ? "browser_timeout" : err.name === "AbortError" ? "cancelled" : /strict mode violation/i.test(err.message) ? "multiple_matches" : "browser_operation_failed"), message: err.message, ...(err.details || {}) } } };
    }
  });
}

const MCP_INSTRUCTIONS = process.env.OPENAGENT_BROWSER_LOCATION === "server"
  ? "Control the OpenAgent server's dedicated Chromium profile. " +
    "This browser belongs to the agent host and can be used from channels and automation. " +
    "Call tabs_context_mcp before tab-specific tools."
  : "Control OpenAgent's dedicated Chromium profile on the current client. " +
    "Call tabs_context_mcp before tab-specific tools. This is not the server's browser.";
const server = new McpServer(
  { name: "agent-in-chrome", version: "3.2.0" },
  { instructions: MCP_INSTRUCTIONS },
);

// Coerce stringly-typed args (some clients send numbers/arrays as strings).
{
  const orig = server.server.setRequestHandler.bind(server.server);
  server.server.setRequestHandler = function (schema, handler) {
    return orig(schema, async (request, extra) => {
      const a = request?.params?.arguments;
      if (a) {
        if (typeof a.tabId === "string" && a.tabId.trim() !== "") a.tabId = Number(a.tabId);
        for (const k of ["coordinate", "start_coordinate", "region"]) {
          if (typeof a[k] === "string") { try { a[k] = JSON.parse(a[k]); } catch {} }
        }
      }
      return handler(request, extra);
    });
  };
}

const n = z.number().finite();
const observe = z.enum(["changes", "compact", "none"]).optional().describe("Text returned: what changed (default), the whole viewport, or none.");
const tabIdParam = z.number().int().positive().describe("Tab ID from tabs_context_mcp. List tabs again after a restart.");

server.tool(
  "tabs_context_mcp",
  "List the browser tabs available to you. Call this once before any other browser tool so you know what tabs exist. Each new task should open its own tab with tabs_create_mcp unless told to reuse one.",
  { createIfEmpty: z.boolean().optional().describe("Open a fresh blank tab if none exist.") },
  (a, extra) => callTool("tabs_context_mcp", a, extra),
);

server.tool(
  "tabs_create_mcp",
  "Open a new blank tab in the background and return its tab ID. Close it with tabs_close_mcp when done.",
  {},
  (a, extra) => callTool("tabs_create_mcp", a, extra),
);

server.tool(
  "tabs_close_mcp",
  'Close one tab, or with scope:"session" every tab you opened. A page with unsaved input can ask first: answer it with browser_dialog.',
  { tabId: tabIdParam.optional(), scope: z.enum(["session"]).optional().describe("Close all tabs this session opened. Use instead of tabId.") },
  { destructiveHint: true },
  (a, extra) => callTool("tabs_close_mcp", a, extra),
);

server.tool(
  "navigate",
  'Open URL in the exact tab or go back/forward. Returns page text with [ref] for form_input and computer, or a load error. observe:"compact" does not wait for images.',
  { url: z.string().describe('URL, or "back"/"forward".'), tabId: tabIdParam, observe },
  (a, extra) => callTool("navigate", a, extra),
);

server.tool(
  "computer",
  "Click via left_click, type, key or scroll in the exact tab, without bringing it to the front. Prefer a ref. The result says what changed, so take a screenshot only for pixels. Wait for specific changes with browser_locate.",
  {
    observe,
    action: z.enum(["left_click", "right_click", "double_click", "triple_click", "type", "screenshot", "wait", "scroll", "key", "left_click_drag", "zoom", "scroll_to", "hover"]).describe("The action to perform."),
    tabId: tabIdParam,
    coordinate: z.array(n).min(2).max(2).optional().describe("(x, y) target. For left_click_drag this is the end point."),
    duration: n.min(0).max(30).optional().describe("Seconds to wait (wait action)."),
    modifiers: z.string().optional().describe('Modifier keys, e.g. "ctrl", "cmd+shift".'),
    ref: z.string().optional().describe("Element ref from any page text (alternative to coordinate)."),
    region: z.array(n).min(4).max(4).optional().describe("(x0,y0,x1,y1) region for zoom."),
    repeat: n.int().min(1).max(100).optional().describe("Repeat count for key."),
    screenshot: z.boolean().optional().describe("Also return a screenshot taken after the action."),
    scroll_direction: z.enum(["up", "down", "left", "right"]).optional().describe("Direction for scroll."),
    scroll_amount: n.min(1).max(10).optional().describe("Scroll ticks (default 3)."),
    start_coordinate: z.array(n).min(2).max(2).optional().describe("(x, y) start for left_click_drag."),
    text: z.string().optional().describe('Text to type, or space-separated keys for the key action (e.g. "Enter", "cmd+a"; cmd means ctrl outside macOS).'),
  },
  (a, extra) => callTool("computer", a, extra),
);

server.tool(
  "browser_dialog",
  "Answer a JavaScript dialog (alert, confirm, prompt, leave page) that a result reported. The page is paused until you do; nothing answers it for you.",
  {
    tabId: tabIdParam,
    action: z.enum(["status", "accept", "dismiss"]).describe("accept is OK or Leave, dismiss is Cancel or Stay."),
    text: z.string().max(10000).optional().describe("Answer for a prompt."),
    observe,
  },
  (a, extra) => callTool("browser_dialog", a, extra),
);

server.tool(
  "find",
  'Find elements by the words in their role, name, text or placeholder, e.g. "search box", "log in button". Literal word match, not meaning. Returns the best 20 with refs, frames included. Cheaper than a screenshot.',
  { query: z.string().trim().min(1).describe("Words on or in the element."), tabId: tabIdParam },
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("find", a, extra),
);

server.tool(
  "form_input",
  "Fill a field, select an option or toggle a checkbox using a page [ref] from navigate, read_page or find. Returns what changed.",
  { observe, ref: z.string().describe("Element ref."), value: z.union([z.string(), z.boolean(), z.number()]).describe("Value to set."), tabId: tabIdParam },
  (a, extra) => callTool("form_input", a, extra),
);

server.tool(
  "get_page_text",
  "Readable text of the page (main content, frames included), stripped of markup. Long pages come in parts; the last line says how to continue.",
  {
    tabId: tabIdParam,
    offset: n.int().min(0).optional().describe("First character, from the previous part."),
    max_chars: n.int().min(1).max(100000).optional().describe("Part size (default 20000)."),
  },
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("get_page_text", a, extra),
);

server.tool(
  "read_page",
  'Page as text with [ref] for form_input and computer, frames included. Prefer filter:"compact": controls with values, headings, status and text in the viewport. Use interactive for all controls or all for the full tree. A cut result says what is missing and how to get it.',
  {
    tabId: tabIdParam,
    filter: z.enum(["interactive", "all", "compact"]).optional().describe('Defaults to "all".'),
    depth: n.int().min(0).max(100).optional().describe("Max element depth (default no limit)."),
    ref_id: z.string().optional().describe("Read only this element's subtree."),
    max_chars: n.int().min(1).max(100000).optional().describe("Output cap (compact 4000, otherwise 40000)."),
    offset: n.int().min(0).optional().describe("First row to return, from a truncated interactive or all result."),
  },
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("read_page", a, extra),
);

server.tool(
  "javascript_tool",
  "Evaluate a JavaScript expression in the page and return its value. Write an expression (no `return`); promises are awaited.",
  { action: z.literal("javascript_exec").describe("Must be 'javascript_exec'."), text: z.string().describe("Expression to evaluate."), tabId: tabIdParam },
  (a, extra) => callTool("javascript_tool", a, extra),
);

server.tool(
  "read_console_messages",
  "Read captured console output for a tab. Always pass a pattern to avoid noise.",
  {
    tabId: tabIdParam,
    pattern: z.string().optional().describe("Regex filter."),
    limit: n.int().min(1).max(MAX_BUFFER).optional().describe("Max messages (default 100)."),
    onlyErrors: z.boolean().optional().describe("Only errors/exceptions."),
    clear: z.boolean().optional().describe("Clear the buffer after reading."),
  },
  (a, extra) => callTool("read_console_messages", a, extra),
);

server.tool(
  "read_network_requests",
  "Read HTTP requests of the current page (recorded from the first tool call on that tab).",
  {
    tabId: tabIdParam,
    urlPattern: z.string().optional().describe("Substring URL filter."),
    limit: n.int().min(1).max(MAX_BUFFER).optional().describe("Max requests (default 100)."),
    clear: z.boolean().optional().describe("Clear the buffer after reading."),
  },
  (a, extra) => callTool("read_network_requests", a, extra),
);

server.tool(
  "resize_window",
  "Resize the browser window / viewport.",
  { width: n.int().min(1).max(16384).describe("Width px."), height: n.int().min(1).max(16384).describe("Height px."), tabId: tabIdParam },
  (a, extra) => callTool("resize_window", a, extra),
);

server.tool(
  "upload_image",
  "Upload a previously captured screenshot to a file input identified by its ref.",
  {
    imageId: z.string().describe("Screenshot ID from computer's screenshot action."),
    tabId: tabIdParam,
    ref: z.string().optional().describe("Ref of the <input type=file> element."),
    filename: z.string().optional().describe('Plain file name (default "screenshot.jpg").'),
  },
  (a, extra) => callTool("upload_image", a, extra),
);

server.tool(
  "list_extensions",
  "List the browser extensions installed in the agent's browser (builtin + agent-installed).",
  {},
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("list_extensions", a, extra),
);

server.tool(
  "install_extension",
  "Install a Chromium extension into the agent's browser from its Chrome Web Store ID (the 32-char id in the store URL), or a path to an unpacked extension. It persists across restarts and loads on every launch. Use for capabilities like a VPN/proxy extension — after installing, open it and sign in / pick options once. Restarts the browser to apply.",
  { source: z.string().describe("Chrome Web Store extension ID (32 chars a–p) or a path to an unpacked extension directory.") },
  (a, extra) => callTool("install_extension", a, extra),
);

server.tool(
  "remove_extension",
  "Remove an agent-installed extension by its id (from list_extensions). Builtins can't be removed. Restarts the browser to apply.",
  { id: z.string().describe("Extension id to remove.") },
  (a, extra) => callTool("remove_extension", a, extra),
);

for (const definition of advancedDefinitions) {
  const schema = jsonToZod(definition.inputSchema, z);
  const readOnly = definition.classification === "read_only";
  server.tool(definition.name, definition.description, schema.shape,
    { readOnlyHint: readOnly, idempotentHint: readOnly, destructiveHint: !readOnly },
    (args, extra) => callTool(definition.name, args, extra));
}

// ── Lifecycle ───────────────────────────────────────────────────────────────
let shuttingDown = false;
async function shutdown() {
  if (shuttingDown) return;
  shuttingDown = true;
  await Promise.allSettled([...controllers.values()].map((owner) => owner.shutdown()));
  process.exit(0);
}
process.on("SIGTERM", shutdown);
process.on("SIGINT", shutdown);
process.on("SIGHUP", shutdown);
process.stdin.on("close", shutdown);

const transport = new StdioServerTransport();
await server.connect(transport);
log("MCP server ready (browser launches lazily on first tool call)");
