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
import { PAGE_SCRIPT } from "./page-script.js";
import { navigationTarget } from "./navigation.js";
import { AdvancedBrowser, BrowserOperationError, configuredBrowserSlots, jsonToZod } from "./browser-advanced.js";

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
    this.sessions = new Map(); // targetId -> { sessionId, injected, netEnabled }
    this.attaching = new Map();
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
    if (this._isPage(info)) this._intForTarget(info.targetId);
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
    for (const [tid, n] of [...this.intByTarget]) {
      if (!alivePages.has(tid)) {
        this.targetById.delete(n);
        this.intByTarget.delete(tid);
        this.sessions.get(tid)?.dispose?.();
        this.sessions.delete(tid);
      }
    }
    return targetInfos;
  }

  async listTabs() {
    const infos = await this.syncTargets();
    const byId = new Map(infos.map((i) => [i.targetId, i]));
    const tabs = [];
    for (const [tid, n] of this.intByTarget) {
      const info = byId.get(tid);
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
    const sess = { sessionId, targetId: tid, connection, injected: false, netEnabled: false,
      dispose: () => { for (const off of listeners.splice(0)) off(); } };
    this.sessions.set(tid, sess);
    try {
      await connection.send("Page.enable", {}, sessionId);
      await connection.send("Runtime.enable", {}, sessionId);
      await connection.send("Log.enable", {}, sessionId).catch(() => {});
      await connection.send("Emulation.setDeviceMetricsOverride", {
        width: VIEWPORT.width, height: VIEWPORT.height, deviceScaleFactor: 1, mobile: false,
      }, sessionId).catch(() => {});
      await connection.send("Page.addScriptToEvaluateOnNewDocument", { source: PAGE_SCRIPT }, sessionId).catch(() => {});

      // Console capture (survives across navigations, capped).
      const pushConsole = (level, text, url) => {
        const arr = this.console.get(tid) || [];
        arr.push({ level, text, url: url || "", timestamp: Date.now() });
        if (arr.length > MAX_BUFFER) arr.splice(0, arr.length - MAX_BUFFER);
        this.console.set(tid, arr);
      };
      listeners.push(connection.on("Runtime.consoleAPICalled", (p) => {
        const text = (p.args || []).map((a) => (a.value !== undefined ? a.value : a.description) ?? "").join(" ");
        pushConsole(p.type || "log", text, p.stackTrace?.callFrames?.[0]?.url);
      }, sessionId));
      listeners.push(connection.on("Log.entryAdded", (p) => {
        if (p.entry) pushConsole(p.entry.level || "info", p.entry.text || "", p.entry.url);
      }, sessionId));

      // Do not observe a previous document while a main-frame navigation is
      // still waiting for its response. A child frame never changes this flag.
      const { frameTree } = await connection.send("Page.getFrameTree", {}, sessionId);
      sess.mainFrame = frameTree.frame.id;
      sess.loaderId = frameTree.frame.loaderId;
      listeners.push(connection.on("Page.frameStartedLoading", ({ frameId }) => {
        if (frameId === sess.mainFrame) sess.pending = true;
      }, sessionId));
      for (const event of ["Page.frameStoppedLoading", "Page.navigatedWithinDocument"]) {
        listeners.push(connection.on(event, ({ frameId }) => {
          if (frameId === sess.mainFrame) sess.pending = false;
        }, sessionId));
      }
      // Reset the ref map / clear network on a real (main-frame) navigation.
      listeners.push(connection.on("Page.frameNavigated", (p) => {
        if (p.frame && !p.frame.parentId) {
          sess.mainFrame = p.frame.id;
          sess.loaderId = p.frame.loaderId;
          sess.pending = false;
          this.network.set(tid, []);
          sess.injected = false;
        }
      }, sessionId));

      await invocation.run({}, () => this.injectPageScript(sess));
      if (this.cdp !== connection || this.sessions.get(tid) !== sess) throw new Error("Browser target detached while attaching");
      return sess;
    } catch (error) {
      sess.dispose();
      if (this.sessions.get(tid) === sess) this.sessions.delete(tid);
      throw error;
    }
  }

  async send(method, params, sess, { signal = invocation.getStore()?.signal } = {}) {
    signal?.throwIfAborted();
    if (this.humanControl && !(method === "Input.dispatchKeyEvent" && params.type === "keyUp") && !(method === "Input.dispatchMouseEvent" && params.type === "mouseReleased")) throw new Error("human_control_active: automation is paused for human control");
    if (!this.cdp || (sess && (sess.connection !== this.cdp || this.sessions.get(sess.targetId) !== sess))) {
      throw new Error("Browser target session is no longer attached");
    }
    return this.cdp.send(method, params, sess?.sessionId, { signal });
  }

  async evaluate(sess, expression, { returnByValue = true, awaitPromise = true, userGesture = false } = {}) {
    const res = await this.send("Runtime.evaluate", {
      expression, returnByValue, awaitPromise, userGesture,
    }, sess);
    return res;
  }

  async injectPageScript(sess) {
    // addScriptToEvaluateOnNewDocument covers future documents; make sure the
    // CURRENT document has the helper too.
    try {
      const check = await this.evaluate(sess, "window.__openagentChrome?.version === 2");
      if (!(check.result && check.result.value)) {
        const installed = await this.evaluate(sess, PAGE_SCRIPT, { returnByValue: false });
        if (installed.exceptionDetails) return;
      }
      sess.injected = true;
    } catch {
      /* page may be mid-navigation; next call retries */
    }
  }

  // Call a window.__openagentChrome.<fn>(...) safely, re-injecting if needed.
  async callPageFn(sess, jsExpr) {
    if (!sess.injected) await this.injectPageScript(sess);
    const res = await this.evaluate(sess, jsExpr, { returnByValue: true });
    if (res.exceptionDetails) {
      throw new Error(res.exceptionDetails.text || "page function error");
    }
    return res.result ? res.result.value : undefined;
  }

  async pageTree(sess, opts, requireReady = false) {
    // Capture viewport and tree in the same renderer task. Never mix documents.
    return this.callPageFn(sess, `(() => {
      if (${requireReady} && (document.readyState === "loading" || !document.body)) return null;
      const options = ${JSON.stringify(opts)};
      const tree = window.__openagentChrome.generateAccessibilityTree(options);
      if (typeof tree !== "string" || options.filter === "compact" || tree.startsWith("Error:")) return tree;
      return tree + "\\n\\nViewport: " + window.innerWidth + "x" + window.innerHeight;
    })()`);
  }

  async enableNetwork(sess, tid) {
    if (sess.netEnabled) return;
    sess.netEnabled = true;
    try { await this.send("Network.enable", {}, sess); }
    catch (error) { sess.netEnabled = false; throw error; }
    const push = (entry) => {
      const arr = this.network.get(tid) || [];
      arr.push(entry);
      if (arr.length > MAX_BUFFER) arr.splice(0, arr.length - MAX_BUFFER);
      this.network.set(tid, arr);
    };
    const offRequest = this.cdp.on("Network.requestWillBeSent", (p) => {
      if (p.request) push({ url: p.request.url, method: p.request.method, status: 0, type: p.type || "Other", timestamp: Date.now() });
    }, sess.sessionId);
    const offResponse = this.cdp.on("Network.responseReceived", (p) => {
      if (p.response) push({ url: p.response.url, method: "", status: p.response.status, statusText: p.response.statusText, type: p.type || "Other", mimeType: p.response.mimeType, timestamp: Date.now() });
    }, sess.sessionId);
    const dispose = sess.dispose;
    sess.dispose = () => { offRequest(); offResponse(); dispose(); };
  }

  async screenshot(sess) {
    const shoot = (quality) => this.send("Page.captureScreenshot", {
      format: "jpeg", quality, optimizeForSpeed: true, captureBeyondViewport: false,
    }, sess);
    let { data } = await shoot(55);
    if (data.length > 500000) ({ data } = await shoot(30));
    const imageId = `screenshot_${randomUUID()}`;
    this.screenshots.set(imageId, data);
    const keys = [...this.screenshots.keys()];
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
          parent_ref: parent ? browser.frameRecord(parent, record).frame_ref : null, url: frame.url() || await browser.abortable(() => frame.evaluate(() => location.href), extra.signal), name: frame.name() };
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

const KEY_MAP = {
  enter: "Enter", return: "Enter", tab: "Tab", escape: "Escape", esc: "Escape",
  backspace: "Backspace", delete: "Delete", space: " ", " ": " ",
  arrowup: "ArrowUp", arrowdown: "ArrowDown", arrowleft: "ArrowLeft", arrowright: "ArrowRight",
  up: "ArrowUp", down: "ArrowDown", left: "ArrowLeft", right: "ArrowRight",
  home: "Home", end: "End", pageup: "PageUp", pagedown: "PageDown",
  f1: "F1", f2: "F2", f3: "F3", f4: "F4", f5: "F5", f6: "F6",
  f7: "F7", f8: "F8", f9: "F9", f10: "F10", f11: "F11", f12: "F12",
};

function parseKeyCombo(keyStr) {
  const parts = keyStr.split("+").map((p) => p.trim().toLowerCase());
  let modifiers = 0;
  let key = "";
  for (const part of parts) {
    if (part === "ctrl" || part === "control") modifiers |= 2;
    else if (part === "alt") modifiers |= 1;
    else if (part === "shift") modifiers |= 8;
    else if (["meta", "cmd", "command", "win", "windows"].includes(part)) modifiers |= 4;
    else key = KEY_MAP[part] || part;
  }
  return { key, modifiers };
}

function parseModifierString(modStr) {
  if (!modStr) return 0;
  let modifiers = 0;
  for (const part of modStr.split("+").map((p) => p.trim().toLowerCase())) {
    if (part === "ctrl" || part === "control") modifiers |= 2;
    else if (part === "alt") modifiers |= 1;
    else if (part === "shift") modifiers |= 8;
    else if (["meta", "cmd", "command", "win", "windows"].includes(part)) modifiers |= 4;
  }
  return modifiers;
}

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
  // A hidden compositor can hold a mouse move for seconds. A real CDP
  // press and release carry their own coordinates and do not need that move.
  const hidden = opts.hidden ?? (await controller.evaluate(sess, "document.hidden")).result?.value;
  if (!hidden) {
    await dispatchMouse(sess, "mouseMoved", x, y, { modifiers });
    await sleep(30);
    if (opts.ref) {
      // A hover may have moved or replaced the original target.
      const current = await controller.callPageFn(sess, "window.__openagentChrome.getRefCoordinates(" + JSON.stringify(opts.ref) + ")");
      if (!current || current.x !== x || current.y !== y) return false;
    }
  }
  try {
    await dispatchMouse(sess, "mousePressed", x, y, { button, clickCount, modifiers, buttons });
    await sleep(30);
  }
  finally {
    await dispatchMouse(sess, "mouseReleased", x, y, { button, clickCount, modifiers, buttons: 0 }, { signal: null });
  }
  return true;
}

// A history traversal can be a same-document navigation with no load event.
function navigationReady(sess, signal, compact) {
  const options = { sessionId: sess.sessionId, timeout: compact ? 3000 : 15000, signal };
  return Promise.race([
    sess.connection.once(compact ? "Page.domContentEventFired" : "Page.loadEventFired", options),
    sess.connection.once("Page.navigatedWithinDocument", {
      ...options, predicate: ({ frameId }) => frameId === sess.mainFrame,
    }),
  ]).catch(() => null);
}

// The action has already been dispatched. A failed, slow or interrupted read
// must never turn it into a retryable mutation. Only retry observation.
async function observeAfter(sess, result, loaderId) {
  if (result.isError) return result;
  const parent = invocation.getStore()?.signal;
  const deadline = AbortSignal.timeout(2000);
  const signal = parent ? AbortSignal.any([parent, deadline]) : deadline;
  const unavailable = () => text(result.content[0].text +
    "\nObservation unavailable. Inspect the same tab before any further action. Do not repeat this action.");
  try {
    return await invocation.run({ signal }, async () => {
      // Allow immediate click handlers and new-document commits to run.
      await sleep(50);
      for (;;) {
        signal.throwIfAborted();
        if (controller.humanControl || controller.sessions.get(sess.targetId) !== sess) return unavailable();
        if (!sess.pending && (!loaderId || sess.loaderId === loaderId)) {
          const before = sess.loaderId;
          try {
            const tree = await controller.pageTree(sess, { filter: "compact" }, true);
            if (controller.humanControl || controller.sessions.get(sess.targetId) !== sess) return unavailable();
            if (typeof tree === "string" && !sess.pending && sess.loaderId === before) {
              return text(result.content[0].text + "\n" + tree);
            }
          } catch (error) {
            if (!/context was destroyed|cannot find context/i.test(error.message)) return unavailable();
          }
        }
        await sleep(50);
      }
    });
  } catch {
    return unavailable();
  }
}

// ── Result helpers ──────────────────────────────────────────────────────────
function text(t) { return { content: [{ type: "text", text: t }] }; }
function toolError(t) { return { content: [{ type: "text", text: t }], isError: true }; }
function textImage(t, base64) {
  return { content: [{ type: "text", text: t }, { type: "image", data: base64, mimeType: "image/jpeg" }] };
}

// ───────────────────────────────────────────────────────────────────────────
// Tool implementations
// ───────────────────────────────────────────────────────────────────────────
async function computerAction(sess, args) {
  const { action } = args;
  let coordinate = args.coordinate;
  let hidden;
  if (args.ref && coordinate) return toolError("Use either ref or coordinate, not both.");
  if (args.ref) {
    const c = await controller.callPageFn(sess, `window.__openagentChrome.getRefCoordinates(${JSON.stringify(args.ref)})`);
    if (!c) return toolError(`Could not resolve ref "${args.ref}" to a current visible target. Refresh find/read_page in this tab.`);
    coordinate = [c.x, c.y];
    hidden = c.hidden;
  }
  const modifiers = parseModifierString(args.modifiers);

  switch (action) {
    case "screenshot": {
      const { base64, imageId } = await controller.screenshot(sess);
      return textImage(`Captured screenshot (${VIEWPORT.width}x${VIEWPORT.height}, jpeg) - ID: ${imageId}`, base64);
    }
    case "left_click":
    case "right_click":
    case "double_click":
    case "triple_click": {
      if (!coordinate) return toolError(`coordinate (or ref) is required for ${action}`);
      const map = { left_click: {}, right_click: { button: "right" }, double_click: { clickCount: 2 }, triple_click: { clickCount: 3 } };
      const clicked = await mouseClick(sess, coordinate[0], coordinate[1], { ...map[action], modifiers, hidden, ref: args.ref });
      if (!clicked) return toolError("Target changed during hover. Refresh find/read_page in this tab.");
      return text(`${action.replace("_", " ")} at (${coordinate[0]}, ${coordinate[1]})`);
    }
    case "hover": {
      if (!coordinate) return toolError("coordinate is required for hover");
      await dispatchMouse(sess, "mouseMoved", coordinate[0], coordinate[1], { modifiers });
      await sleep(150);
      return text(`Hovered at (${coordinate[0]}, ${coordinate[1]})`);
    }
    case "type": {
      if (!args.text) return toolError("text is required for type");
      await controller.send("Input.insertText", { text: args.text }, sess);
      return text("Text inserted.");
    }
    case "key": {
      if (!args.text) return toolError("text is required for key");
      const repeat = Math.min(args.repeat || 1, 100);
      const keys = args.text.split(" ").filter(Boolean);
      for (let r = 0; r < repeat; r++) {
        for (const keyStr of keys) {
          const { key, modifiers: keyMod } = parseKeyCombo(keyStr);
          const isChar = key.length === 1;
          const common = {
            key, modifiers: keyMod,
            code: isChar ? (/[a-z]/i.test(key) ? `Key${key.toUpperCase()}` : key) : key,
            windowsVirtualKeyCode: isChar ? key.toUpperCase().charCodeAt(0) : undefined,
          };
          try {
            await controller.send("Input.dispatchKeyEvent", { type: "keyDown", text: isChar && !keyMod ? key : undefined, ...common }, sess);
          } finally {
            await controller.send("Input.dispatchKeyEvent", { type: "keyUp", ...common }, sess, { signal: null });
          }
          await sleep(20);
        }
      }
      return text("Key input dispatched.");
    }
    case "scroll": {
      if (!coordinate) return toolError("coordinate is required for scroll");
      const dir = args.scroll_direction || "down";
      const amount = Math.min(args.scroll_amount || 3, 10);
      const deltaX = dir === "left" ? -amount * 100 : dir === "right" ? amount * 100 : 0;
      const deltaY = dir === "up" ? -amount * 100 : dir === "down" ? amount * 100 : 0;
      const params = JSON.stringify([...coordinate, deltaX, deltaY, modifiers]);
      const route = await controller.callPageFn(sess, "window.__openagentChrome.scrollBackground(..." + params + ")");
      if (route === "wheel") {
        await controller.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: coordinate[0], y: coordinate[1], deltaX, deltaY, modifiers }, sess);
        await sleep(args.observe ? 50 : 300);
      } else if (route !== "scrolled") {
        return toolError(route === "modifiers" ? "Modified scrolling requires a visible tab." : "Scroll target unavailable.");
      }
      if (args.observe) return text("Scroll dispatched.");
      const { base64 } = await controller.screenshot(sess);
      return textImage(`Scrolled ${dir} by ${amount} at (${coordinate[0]}, ${coordinate[1]})`, base64);
    }
    case "scroll_to": {
      if (args.ref) await controller.callPageFn(sess, `window.__openagentChrome.scrollToRef(${JSON.stringify(args.ref)})`);
      else if (coordinate) await controller.evaluate(sess, `window.scrollTo(${coordinate[0]}, ${coordinate[1]})`);
      else return toolError("coordinate or ref is required for scroll_to");
      if (!args.observe) await sleep(250);
      return text("Scrolled to target.");
    }
    case "wait": {
      const d = Math.min(args.duration ?? 1, 30);
      await sleep(d * 1000);
      return text(`Waited ${d}s`);
    }
    case "left_click_drag": {
      if (!args.start_coordinate || !coordinate) return toolError("start_coordinate and coordinate are required for left_click_drag");
      const [sx, sy] = args.start_coordinate;
      const [ex, ey] = coordinate;
      await dispatchMouse(sess, "mouseMoved", sx, sy, { modifiers });
      await sleep(30);
      try {
        await dispatchMouse(sess, "mousePressed", sx, sy, { button: "left", modifiers, buttons: 1, clickCount: 1 });
        for (let i = 1; i <= 10; i++) {
          await dispatchMouse(sess, "mouseMoved", sx + ((ex - sx) * i) / 10, sy + ((ey - sy) * i) / 10, { modifiers, buttons: 1 });
          await sleep(16);
        }
      } finally {
        await dispatchMouse(sess, "mouseReleased", ex, ey, { button: "left", modifiers, buttons: 0, clickCount: 1 }, { signal: null });
      }
      return text(`Dragged from (${sx}, ${sy}) to (${ex}, ${ey})`);
    }
    case "zoom": {
      if (!args.region || args.region.length !== 4) return toolError("region [x0,y0,x1,y1] is required for zoom");
      const [x0, y0, x1, y1] = args.region;
      const clip = { x: x0, y: y0, width: Math.max(1, x1 - x0), height: Math.max(1, y1 - y0), scale: 2 };
      const { data } = await controller.send("Page.captureScreenshot", { format: "jpeg", quality: 80, clip }, sess);
      return textImage(`Zoom region [${args.region.join(", ")}]`, data);
    }
    default:
      return toolError(`Unknown computer action: ${action}`);
  }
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
    }
    if (tabs.length === 0) return text("No tabs open. Call again with createIfEmpty: true to open one.");
    let out = "Tab Context:\n- Available tabs:\n";
    for (const t of tabs) out += `  • tabId ${t.tabId}: "${t.title}" (${t.url})\n`;
    return { content: [{ type: "text", text: JSON.stringify({ availableTabs: tabs }) + "\n\n" + out }] };
  },

  async tabs_create_mcp() {
    const { targetId } = await controller.cdp.send("Target.createTarget", { url: "about:blank", background: true });
    const tabId = controller._intForTarget(targetId);
    const tabs = await controller.listTabs();
    let out = `Created new tab. Tab ID: ${tabId}\n\nTab Context:\n- Available tabs:\n`;
    for (const t of tabs) out += `  • tabId ${t.tabId}: "${t.title}" (${t.url})\n`;
    return text(out);
  },

  async navigate(args) {
    const { url, tabId } = args;
    const sess = await controller.ensureAttached(tabId);

    const compact = args.observe === "compact";
    const history = url === "back" || url === "forward";
    let entryId, target;
    if (history) {
      const hist = await controller.send("Page.getNavigationHistory", {}, sess);
      const idx = hist.currentIndex + (url === "back" ? -1 : 1);
      if (idx < 0 || idx >= hist.entries.length) return text(`Cannot go ${url}: no ${url} history.`);
      entryId = hist.entries[idx].id;
    } else {
      const resolved = navigationTarget(url);
      if (resolved.error) return toolError(resolved.error);
      target = resolved.url;
    }
    const waiting = new AbortController();
    const parent = invocation.getStore()?.signal;
    const signal = parent ? AbortSignal.any([parent, waiting.signal]) : waiting.signal;
    const ready = navigationReady(sess, signal, compact);
    let nav;
    try {
      nav = history
        ? await controller.send("Page.navigateToHistoryEntry", { entryId }, sess)
        : await controller.send("Page.navigate", { url: target }, sess);
      if (nav.isDownload || nav.errorText === "net::ERR_ABORTED") {
        return text("Navigation dispatched. Check downloads and tab state before another action.");
      }
      if (nav.errorText) return toolError("Navigation failed: " + nav.errorText);
      const loaded = history || nav.loaderId ? await ready : true;
      if (compact) {
        const sent = text("Navigation dispatched.");
        if (!loaded && history) return text("History navigation dispatched. Inspect the same tab without repeating it.");
        return observeAfter(sess, sent, nav.loaderId);
      }
    } finally {
      waiting.abort();
    }
    await sleep(200);
    const tabs = await controller.listTabs();
    const me = tabs.find((t) => t.tabId === Number(tabId));
    if (!me) return text("Navigation dispatched. The original tab is no longer available.");
    const pages = tabs.map((t, i) => `${i + 1}: ${t.url}${t.tabId === Number(tabId) ? " [selected]" : ""}`).join("\n");
    return text(`Navigated to ${me.url}.\n## Pages\n${pages}`);
  },

  async computer(args) {
    const sess = await controller.ensureAttached(args.tabId);
    // CDP input and captures already target this session. Activating a tab
    // steals focus and adds a round trip, including for stale refs and waits.
    const result = await computerAction(sess, args);
    if (!args.observe || result.content.length > 1) return result;
    return observeAfter(sess, result);
  },

  async read_page(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const opts = { filter: args.filter, depth: args.depth, max_chars: args.max_chars, ref_id: args.ref_id };
    const tree = await controller.pageTree(sess, opts);
    if (typeof tree !== "string") return toolError("Could not generate accessibility tree");
    if (tree.startsWith("Error:")) return toolError(tree);
    return text(tree);
  },

  async get_page_text(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const raw = await controller.callPageFn(sess, "window.__openagentChrome.getPageText()");
    try {
      const d = JSON.parse(raw);
      return text(`Title: ${d.title}\nURL: ${d.url}\nSource: <${d.sourceTag}>\n\n${d.text}`);
    } catch {
      return toolError(String(raw || "Could not extract page text"));
    }
  },

  async find(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const results = (await controller.callPageFn(sess, `window.__openagentChrome.findElements(${JSON.stringify(args.query)})`)) || [];
    if (results.length === 0) return text(`No elements found matching "${args.query}"`);
    let out = `Found ${results.length} element(s) matching "${args.query}":\n\n`;
    for (const r of results) out += `[${r.ref}] ${r.role} "${r.name}" at (${r.coordinates[0]}, ${r.coordinates[1]})\n`;
    return text(out);
  },

  async form_input(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const result = await controller.callPageFn(
      sess,
      `window.__openagentChrome.setFormValue(${JSON.stringify(args.ref)}, ${JSON.stringify(args.value)})`,
    );
    if (result && result.error) return toolError(`Error: ${result.error}`);
    const receipt = text("Form input dispatched.");
    return args.observe ? observeAfter(sess, receipt) : receipt;
  },

  async javascript_tool(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const res = await controller.evaluate(sess, args.text, { returnByValue: true, awaitPromise: true, userGesture: true });
    if (res.exceptionDetails) return toolError(`Error: ${res.exceptionDetails.text || JSON.stringify(res.exceptionDetails)}`);
    const val = res.result;
    if (!val || val.type === "undefined") return text("undefined");
    return text(val.value !== undefined ? JSON.stringify(val.value) : val.description || String(val));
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
    return text(`Console messages (${msgs.length}):\n` + msgs.map((m) => `[${m.level}] ${m.text}${m.url ? ` (${m.url})` : ""}`).join("\n"));
  },

  async read_network_requests(args) {
    const tid = controller.targetForTab(args.tabId);
    const sess = await controller.ensureAttached(args.tabId);
    await controller.enableNetwork(sess, tid);
    let reqs = (controller.network.get(tid) || []).slice();
    if (args.urlPattern) reqs = reqs.filter((r) => r.url.includes(args.urlPattern));
    reqs = reqs.slice(-(args.limit || 100));
    if (args.clear) controller.network.set(tid, []);
    if (reqs.length === 0) return text("No network requests captured yet (they are recorded from the moment this tool is first called on a tab).");
    return text(`Network requests (${reqs.length}):\n` + reqs.map((r) => `${r.method || ""} ${r.url} ${r.status ? `→ ${r.status}` : "(pending)"}${r.mimeType ? ` [${r.mimeType}]` : ""}`.trim()).join("\n"));
  },

  async resize_window(args) {
    const sess = await controller.ensureAttached(args.tabId);
    const { windowId } = await controller.send("Browser.getWindowForTarget", { targetId: controller.targetForTab(args.tabId) }, sess).catch(() => ({}));
    if (windowId !== undefined) {
      await controller.cdp.send("Browser.setWindowBounds", { windowId, bounds: { width: args.width, height: args.height } });
    }
    await controller.send("Emulation.setDeviceMetricsOverride", { width: args.width, height: args.height, deviceScaleFactor: 1, mobile: false }, sess);
    return text(`Resized window to ${args.width}x${args.height}`);
  },

  async upload_image(args) {
    const base64 = controller.screenshots.get(args.imageId);
    if (!base64) return toolError(`Image ${args.imageId} not found. Take a screenshot first.`);
    if (!args.ref) return toolError("A file-input `ref` is required. Use read_page/find to get the file input's ref, then call upload_image with it.");
    const sess = await controller.ensureAttached(args.tabId);

    const tmp = path.join(os.tmpdir(), `openagent-upload-${Date.now()}-${args.filename || "image.png"}`);
    fs.writeFileSync(tmp, Buffer.from(base64, "base64"));
    try {
      const objRes = await controller.evaluate(sess, `window.__openagentChrome.resolveRef(${JSON.stringify(args.ref)})`, { returnByValue: false });
      const objectId = objRes.result && objRes.result.objectId;
      if (!objectId) return toolError(`Could not resolve ref "${args.ref}" to an element.`);
      await controller.send("DOM.setFileInputFiles", { files: [tmp], objectId }, sess);
      return text(`Uploaded ${args.filename || "image.png"} to ${args.ref}.`);
    } catch (e) {
      return toolError(`Upload failed: ${e.message}. The ref must point to an <input type="file"> element.`);
    } finally {
      try { fs.rmSync(tmp, { force: true }); } catch {}
    }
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
async function callTool(name, args, extra = {}) {
  return invocation.run({ signal: extra.signal }, async () => {
    try {
      extra.signal?.throwIfAborted();
      if (advancedToolNames.has(name)) {
        const result = await callAdvanced(name, args || {}, extra);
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
        return { content: [{ type: "text", text: JSON.stringify(result) }], structuredContent: result };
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
      return await handler(args || {});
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
  { name: "agent-in-chrome", version: "3.1.0" },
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
const observe = z.literal("compact").optional().describe("Return current visible controls and refs in this call. Prefer this over a separate read or screenshot.");
const tabIdParam = z.number().int().positive().describe("Opaque tab ID from the current tabs_context_mcp result. List tabs again after a controller restart.");

server.tool(
  "tabs_context_mcp",
  "List the browser tabs available to you. Call this once before any other browser tool so you know what tabs exist. Each new task should open its own tab with tabs_create_mcp unless told to reuse one.",
  { createIfEmpty: z.boolean().optional().describe("Open a fresh blank tab if none exist.") },
  (a, extra) => callTool("tabs_context_mcp", a, extra),
);

server.tool(
  "tabs_create_mcp",
  "Open a new blank tab and return its tab ID.",
  {},
  (a, extra) => callTool("tabs_create_mcp", a, extra),
);

server.tool(
  "navigate",
  'Open URL in the exact tab, or navigate back/forward. Prefer observe:"compact" for controls at DOM readiness without waiting for media.',
  { url: z.string().describe('URL, or "back"/"forward".'), tabId: tabIdParam, observe },
  (a, extra) => callTool("navigate", a, extra),
);

server.tool(
  "computer",
  'Click via left_click, type, key or scroll in the exact tab. Prefer a ref with observe:"compact". Wait for specific changes with browser_locate. Use screenshots only for pixels.',
  {
    observe,
    action: z.enum(["left_click", "right_click", "double_click", "triple_click", "type", "screenshot", "wait", "scroll", "key", "left_click_drag", "zoom", "scroll_to", "hover"]).describe("The action to perform."),
    tabId: tabIdParam,
    coordinate: z.array(n).min(2).max(2).optional().describe("(x, y) target. For left_click_drag this is the end point."),
    duration: n.min(0).max(30).optional().describe("Seconds to wait (wait action)."),
    modifiers: z.string().optional().describe('Modifier keys, e.g. "ctrl", "cmd+shift".'),
    ref: z.string().optional().describe("Element ref from find/read_page (alternative to coordinate)."),
    region: z.array(n).min(4).max(4).optional().describe("(x0,y0,x1,y1) region for zoom."),
    repeat: n.int().min(1).max(100).optional().describe("Repeat count for key."),
    scroll_direction: z.enum(["up", "down", "left", "right"]).optional().describe("Direction for scroll."),
    scroll_amount: n.min(1).max(10).optional().describe("Scroll ticks (default 3)."),
    start_coordinate: z.array(n).min(2).max(2).optional().describe("(x, y) start for left_click_drag."),
    text: z.string().optional().describe('Text to type, or space-separated keys for the key action (e.g. "Enter", "cmd+a").'),
  },
  (a, extra) => callTool("computer", a, extra),
);

server.tool(
  "find",
  'Find elements by natural-language description or visible text (e.g. "search box", "log in button", "post title containing cats"). Returns up to 20 matches with refs usable by computer/form_input. The cheapest way to locate something — prefer it over screenshots.',
  { query: z.string().trim().min(1).describe("What to find."), tabId: tabIdParam },
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("find", a, extra),
);

server.tool(
  "form_input",
  'Fill a field, select an option or toggle a checkbox by its ref. Prefer observe:"compact" to include the resulting controls.',
  { observe, ref: z.string().describe("Element ref."), value: z.union([z.string(), z.boolean(), z.number()]).describe("Value to set."), tabId: tabIdParam },
  (a, extra) => callTool("form_input", a, extra),
);

server.tool(
  "get_page_text",
  "Extract the main readable text of the page (article/body), stripped of markup. Ideal for reading posts, comments, and articles cheaply.",
  { tabId: tabIdParam },
  { readOnlyHint: true, idempotentHint: true, destructiveHint: false },
  (a, extra) => callTool("get_page_text", a, extra),
);

server.tool(
  "read_page",
  'Accessibility snapshot with refs. Prefer filter:"compact" for viewport controls, headings and status. Use interactive for all controls or all for the full tree. Narrow with depth or ref_id.',
  {
    tabId: tabIdParam,
    filter: z.enum(["interactive", "all", "compact"]).optional().describe('Defaults to "all".'),
    depth: n.int().min(0).max(100).optional().describe("Max depth (compact 64, otherwise 15)."),
    ref_id: z.string().optional().describe("Read only this element's subtree."),
    max_chars: n.int().min(1).max(100000).optional().describe("Output cap (compact 4000, otherwise 50000)."),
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
  "Read HTTP requests captured for a tab (recorded from the first time this tool is called on that tab).",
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
    filename: z.string().optional().describe('Filename (default "image.png").'),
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
