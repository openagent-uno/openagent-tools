#!/usr/bin/env node
// Interactive browser session with an authenticated live view.
//
// Launches the same dedicated browser Agent in Chrome uses (profile, flags,
// egress proxy relay) without any model, opens a URL and serves a WebSocket
// live view: screencast frames out, pointer/keyboard input in. A person uses
// it to sign in, pass a site verification or configure the profile once; the
// agent later reuses the profile. The session ends on {"type":"done"}, after
// --timeout seconds or on SIGTERM, always closing the browser cleanly so its
// cookies are flushed to the profile.
//
// Env: OPENAGENT_BROWSER_LIVE_TOKEN (required, >= 32 chars, Bearer token for
// every live-view connection), OPENAGENT_CHROME_PROFILE_DIR, OPENAGENT_CHROME_PROXY,
// OPENAGENT_CHROME_CDP_PORT. Stdout carries one final JSON status line.

import http from "node:http";
import crypto from "node:crypto";
import fs from "node:fs";
import { fileURLToPath } from "node:url";
import { WebSocketServer } from "ws";
import { CDP_PORT, ensureBrowser, closeDedicatedBrowser } from "./browser.js";
import { CDPConnection } from "./cdp.js";

const MAX_MESSAGE_BYTES = 64 * 1024;
const FRAME_ACK_TIMEOUT_MS = 5000;
const SPECIAL_KEYS = {
  Enter: 13, Backspace: 8, Tab: 9, Escape: 27, Delete: 46,
  ArrowLeft: 37, ArrowUp: 38, ArrowRight: 39, ArrowDown: 40, Home: 36, End: 35, PageUp: 33, PageDown: 34,
};
const BUTTONS = new Set(["left", "middle", "right"]);

export function parseArgs(argv) {
  const options = { url: "about:blank", listen: "127.0.0.1:9300", timeout: 1800, quality: 60, maxWidth: 1280, inFlight: 2 };
  for (let i = 0; i < argv.length; i += 1) {
    const [key, value] = [argv[i], argv[i + 1]];
    if (key === "--url") { options.url = value; i += 1; }
    else if (key === "--listen") { options.listen = value; i += 1; }
    else if (key === "--timeout") { options.timeout = Number(value); i += 1; }
    else if (key === "--quality") { options.quality = Number(value); i += 1; }
    else if (key === "--max-width") { options.maxWidth = Number(value); i += 1; }
    else if (key === "--frames-in-flight") { options.inFlight = Number(value); i += 1; }
    else throw new Error(`unknown argument ${key}`);
  }
  const target = new URL(options.url);
  if (!["http:", "https:", "about:"].includes(target.protocol)) throw new Error("--url must be http(s)");
  const separator = options.listen.lastIndexOf(":");
  options.host = options.listen.slice(0, separator) || "127.0.0.1";
  options.port = Number(options.listen.slice(separator + 1));
  if (!Number.isInteger(options.port) || options.port < 1 || options.port > 65535) throw new Error("--listen needs host:port");
  if (!(options.timeout >= 30 && options.timeout <= 86400)) throw new Error("--timeout must be 30-86400 seconds");
  if (!(Number.isInteger(options.quality) && options.quality >= 20 && options.quality <= 95)) throw new Error("--quality must be 20-95");
  if (!(Number.isInteger(options.maxWidth) && options.maxWidth >= 320 && options.maxWidth <= 2560)) throw new Error("--max-width must be 320-2560");
  if (!(Number.isInteger(options.inFlight) && options.inFlight >= 1 && options.inFlight <= 4)) throw new Error("--frames-in-flight must be 1-4");
  return options;
}

export function authorized(header, token) {
  const expected = Buffer.from(`Bearer ${token}`);
  const actual = Buffer.from(String(header || ""));
  return actual.length === expected.length && crypto.timingSafeEqual(actual, expected);
}

/** Translate one validated viewer message into CDP input commands. */
export function inputCommands(message, frame) {
  const width = frame?.deviceWidth || 0, height = frame?.deviceHeight || 0;
  const point = (m) => {
    if (!(m.x >= 0 && m.x <= 1 && m.y >= 0 && m.y <= 1) || !width || !height) throw new Error("x/y must be 0-1 within a frame");
    return { x: Math.round(m.x * width), y: Math.round(m.y * height) };
  };
  switch (message.type) {
    case "mouse": {
      const types = { press: "mousePressed", release: "mouseReleased", move: "mouseMoved" };
      if (!types[message.action]) throw new Error("mouse.action must be press, release or move");
      const button = message.action === "move" ? "none" : (BUTTONS.has(message.button) ? message.button : "left");
      return [["Input.dispatchMouseEvent", { type: types[message.action], ...point(message), button, clickCount: message.action === "move" ? 0 : 1 }]];
    }
    case "wheel":
      return [["Input.dispatchMouseEvent", { type: "mouseWheel", ...point(message), deltaX: Number(message.dx) || 0, deltaY: Number(message.dy) || 0 }]];
    case "text":
      if (typeof message.text !== "string" || !message.text || message.text.length > 2000) throw new Error("text must be 1-2000 characters");
      return [["Input.insertText", { text: message.text }]];
    case "key": {
      const code = SPECIAL_KEYS[message.key];
      if (!code) throw new Error("key must be a supported special key");
      const modifiers = (message.shift ? 8 : 0) | (message.ctrl ? 2 : 0) | (message.alt ? 1 : 0) | (message.meta ? 4 : 0);
      const base = { key: message.key, code: message.key, windowsVirtualKeyCode: code, modifiers };
      // Enter needs the character event that Chromium uses for native button and form activation.
      const producesCharacter = message.key === "Enter" && !message.ctrl && !message.alt && !message.meta;
      const down = producesCharacter ? { type: "keyDown", text: "\r" } : { type: "rawKeyDown" };
      return [["Input.dispatchKeyEvent", { ...base, ...down }],
        ["Input.dispatchKeyEvent", { type: "keyUp", ...base }]];
    }
    case "navigate": {
      const url = new URL(String(message.url));
      if (!["http:", "https:"].includes(url.protocol)) throw new Error("navigate.url must be http(s)");
      return [["Page.navigate", { url: url.href }]];
    }
    case "back":
      return [["Runtime.evaluate", { expression: "history.back()" }]];
    default:
      throw new Error("unsupported message type");
  }
}

// Serialize changes to the screencast, never viewer input. A popup may disappear
// at any await. Keep the current stream until a replacement has a real frame.
export function createLiveStream(cdp, screencast, { onFrame, onPage, onError }) {
  let active, candidate, refreshing;
  let changes = Promise.resolve();
  const enqueue = (operation) => {
    const result = changes.then(operation);
    changes = result.catch(() => {});
    return result;
  };
  const detach = (page) => {
    if (page?.sessionId) void cdp.send("Target.detachFromTarget", { sessionId: page.sessionId }).catch(() => {});
  };
  const publish = (page, params) => {
    page.frame = params.metadata;
    onFrame(params, page);
  };
  cdp.on("Page.screencastFrame", (params, sid) => {
    // Acknowledge even a retiring stream, always on its own CDP session.
    void cdp.send("Page.screencastFrameAck", { sessionId: params.sessionId }, sid).catch(() => {});
    if (sid === candidate?.sessionId) candidate.latest = params;
    else if (sid === active?.sessionId && !active.lost) publish(active, params);
  }, "*");
  cdp.on("Page.frameNavigated", (params, sid) => {
    if (params.frame.parentId) return;
    if (sid === candidate?.sessionId) {
      candidate.url = params.frame.url;
      delete candidate.latest;
    } else if (sid === active?.sessionId && !active.lost) {
      // The same target and CDP session can now host a different document.
      active.marker = Symbol();
      onPage(params.frame.url);
    }
  }, "*");
  function dialogState(sid, open) {
    const page = [active, candidate].find((item) => item?.sessionId === sid);
    if (page) page.dialogOpen = open;
  }
  // Only keep the state of a JavaScript dialog. Never read or relay its contents.
  cdp.on("Page.javascriptDialogOpening", (_, sid) => dialogState(sid, true), "*");
  cdp.on("Page.javascriptDialogClosed", (_, sid) => dialogState(sid, false), "*");

  async function start(page, signal) {
    // Register the listener before starting. Chromium can deliver the first
    // image before replying, including on an otherwise completely static page.
    const waiting = new AbortController();
    const until = AbortSignal.any([signal, waiting.signal, page.lifetime.signal]);
    try {
      const [frame] = await Promise.all([
        cdp.once("Page.screencastFrame", { sessionId: page.sessionId, signal: until }),
        cdp.send("Page.startScreencast", screencast, page.sessionId, { signal: until }),
      ]);
      if (!frame || page.lost) throw new Error("Browser stream unavailable");
    } finally {
      waiting.abort();
    }
  }
  async function follow({ targetId, openerId }, signal = AbortSignal.timeout(4000)) {
    const next = { targetId, openerId, marker: Symbol(), lifetime: new AbortController() };
    candidate = next;
    try {
      const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true }, undefined, { signal });
      next.sessionId = sessionId;
      await cdp.send("Page.enable", {}, sessionId, { signal });
      // The initial tab may have nothing to paint until the first navigation.
      // A replacement must be visibly ready before retiring a working stream.
      if (active) {
        await start(next, signal);
        // Navigation can invalidate the first JPEG before start resolves.
        // Do not drop the previous page until the new document has painted.
        while (!next.latest && !next.lost) {
          await cdp.once("Page.screencastFrame", {
            sessionId, signal: AbortSignal.any([signal, next.lifetime.signal]),
          });
        }
      } else await cdp.send("Page.startScreencast", screencast, sessionId, { signal });
      if (next.lost) throw new Error("Browser page unavailable");
      const previous = active;
      active = next;
      candidate = undefined;
      detach(previous);
      if (next.url) onPage(next.url);
      if (next.latest) publish(active, next.latest);
      delete next.latest;
    } finally {
      if (candidate === next) {
        candidate = undefined;
        detach(next);
      }
    }
  }
  async function restore(page) {
    if (active !== page) return;
    const signal = AbortSignal.timeout(4000);
    const { targetInfos } = await cdp.send("Target.getTargets", {}, undefined, { signal });
    const pages = targetInfos.filter((t) => t.type === "page");
    const target = pages.find((t) => t.targetId === page.targetId)
      ?? pages.find((t) => t.targetId === page.openerId) ?? pages.at(-1);
    if (!target) throw new Error("Browser page unavailable");
    await follow(target, signal);
  }
  const lost = (matches) => {
    if (candidate && matches(candidate)) {
      candidate.lost = true;
      candidate.lifetime.abort();
    }
    const page = active;
    if (!page || page.lost || !matches(page)) return;
    page.lost = true;
    page.lifetime.abort();
    void enqueue(() => restore(page)).catch(onError);
  };
  cdp.on("Target.targetDestroyed", ({ targetId }) => lost((page) => page.targetId === targetId));
  cdp.on("Target.detachedFromTarget", ({ sessionId }) => lost((page) => page.sessionId === sessionId));
  cdp.on("Target.targetCreated", ({ targetInfo }) => {
    if (targetInfo.type !== "page" || !targetInfo.openerId) return;
    void enqueue(async () => {
      if (targetInfo.targetId === active?.targetId) return;
      try { await follow(targetInfo); }
      catch {
        // A short-lived popup can close before attach. Its opener stays live.
        if (active?.lost) await restore(active);
      }
    }).catch(onError);
  });

  return {
    open: (target, url) => enqueue(async () => {
      await follow(target);
      await cdp.send("Page.navigate", { url }, active.sessionId);
    }),
    refresh() {
      // Reuse the negotiated stream geometry, JPEG quality and frame credits.
      // One in-flight refresh covers concurrent viewers. No periodic polling.
      refreshing ??= enqueue(async () => {
        const page = active;
        if (page.lost) return restore(page);
        const signal = AbortSignal.timeout(4000);
        try {
          await cdp.send("Page.getLayoutMetrics", {}, page.sessionId, { signal });
          await cdp.send("Page.stopScreencast", {}, page.sessionId, { signal });
          await start(page, signal);
        } catch {
          await restore(page);
        }
      }).finally(() => { refreshing = undefined; });
      return refreshing;
    },
    activePage: () => active,
    async input(message, reportTimeout) {
      const page = active;
      if (page.lost) throw new Error("Browser page unavailable");
      const commands = inputCommands(message, page.frame);
      try {
        for (const [method, params] of commands) await cdp.send(method, params, page.sessionId);
      } catch (error) {
        if (error instanceof Error && /^CDP command '.+' timed out /.test(error.message)) reportTimeout?.();
        // A failed command may already have taken effect. Repair observation
        // only, without retrying input or sending part of it to another tab.
        void enqueue(() => restore(page)).catch(onError);
        throw new Error("Browser input could not be confirmed");
      }
    },
  };
}

export function diagnosticPart(message) {
  if (message.type === "mouse" && message.action === "press" && message.trace === "first") return "first";
  if (message.type === "mouse" && message.action === "release" && message.trace === "last") return "last";
  if (message.type === "key" && message.trace === "single") return "single";
}

async function main() {
  const options = parseArgs(process.argv.slice(2));
  const token = process.env.OPENAGENT_BROWSER_LIVE_TOKEN || "";
  if (token.length < 32) throw new Error("OPENAGENT_BROWSER_LIVE_TOKEN must be at least 32 characters");

  const port = CDP_PORT;
  const launched = await ensureBrowser({ port });
  const cdp = new CDPConnection(launched.wsUrl);
  await cdp.connect();

  // Flow control: each viewer has at most --frames-in-flight unacknowledged frames
  // (binary JPEG) and acknowledges each with {"type":"frame_ack"} once shown; frames
  // arriving meanwhile replace the pending one. Two in flight hide one network round
  // trip without letting frames queue on a slow link.
  const viewers = new Map();
  let frame = null, finished = false;
  const broadcast = (payload) => {
    const text = JSON.stringify(payload);
    for (const viewer of viewers.keys()) if (viewer.readyState === 1) viewer.send(text);
  };
  const deliver = (viewer, state) => {
    if (!state.latest || viewer.readyState !== 1) return;
    if (state.inFlight >= options.inFlight) {
      // A static page may never paint again. Schedule one wakeup for the newest
      // pending JPEG, relative to the last send, not the last image received.
      if (!state.wakeup) {
        const remaining = FRAME_ACK_TIMEOUT_MS - (Date.now() - state.sentAt);
        state.wakeup = setTimeout(() => {
          state.wakeup = undefined;
          if (viewer.bufferedAmount) {
            // The previous image is still queued in the transport.
            state.sentAt = Date.now();
            deliver(viewer, state);
            return;
          }
          state.inFlight = 0;
          deliver(viewer, state);
        }, Math.max(0, remaining));
        state.wakeup.unref();
      }
      return;
    }
    clearTimeout(state.wakeup);
    state.wakeup = undefined;
    const active = stream.activePage();
    if (active.lost || state.latestMarker !== active.marker) {
      state.latest = null;
      return;
    }
    if (state.sentMarker !== state.latestMarker) {
      state.view = (state.view ?? 0) + 1;
      viewer.send(JSON.stringify({ type: "frame_target", view: state.view }));
    }
    viewer.send(state.latest, { binary: true });
    state.sentMarker = state.latestMarker;
    state.latest = null; state.inFlight += 1; state.sentAt = Date.now();
  };
  const screencast = { format: "jpeg", quality: options.quality, maxWidth: options.maxWidth, maxHeight: Math.round(options.maxWidth * 0.75), everyNthFrame: 1 };

  function onFrame(params, page) {
    const resized = !frame || frame.deviceWidth !== params.metadata.deviceWidth || frame.deviceHeight !== params.metadata.deviceHeight;
    frame = params.metadata;
    if (resized) broadcast({ type: "viewport", width: frame.deviceWidth, height: frame.deviceHeight });
    const jpeg = Buffer.from(params.data, "base64");
    for (const [viewer, state] of viewers) {
      state.latest = jpeg;
      state.latestMarker = page.marker;
      deliver(viewer, state);
    }
  }
  await cdp.send("Target.setDiscoverTargets", { discover: true });
  const stream = createLiveStream(cdp, screencast, {
    onFrame,
    onPage: (url) => broadcast({ type: "page", url }),
    onError: () => broadcast({ type: "error", error: "Browser stream unavailable" }),
  });
  const pages = (await cdp.send("Target.getTargets")).targetInfos.filter((t) => t.type === "page");
  const first = pages[0] ?? await cdp.send("Target.createTarget", { url: "about:blank" });
  await stream.open(first, options.url);

  async function finish(status, code = 0) {
    if (finished) return;
    finished = true;
    broadcast({ type: "closed", status });
    for (const viewer of viewers.keys()) { try { viewer.close(1000, status); } catch {} }
    server.close();
    await closeDedicatedBrowser(cdp, { ownsBrowser: launched.ownsBrowser, browserPid: launched.pid, port });
    process.stdout.write(JSON.stringify({ status }) + "\n");
    process.exit(code);
  }

  const server = http.createServer((request, response) => {
    if (request.url === "/health") { response.writeHead(200, { "Content-Type": "application/json" }).end('{"ready":true}'); return; }
    response.writeHead(404).end();
  });
  const live = new WebSocketServer({ noServer: true, maxPayload: MAX_MESSAGE_BYTES });
  server.on("upgrade", (request, socket, head) => {
    if (new URL(request.url, "http://x").pathname !== "/live" || !authorized(request.headers.authorization, token)) {
      socket.end("HTTP/1.1 401 Unauthorized\r\n\r\n");
      return;
    }
    live.handleUpgrade(request, socket, head, (viewer) => {
      const state = { inFlight: 0, sentAt: 0, latest: null };
      viewers.set(viewer, state);
      viewer.on("close", () => {
        clearTimeout(state.wakeup);
        viewers.delete(viewer);
      });
      const refresh = () => {
        if (state.refreshing) return;
        state.refreshing = true;
        stream.refresh().catch(() => {
          if (viewer.readyState === 1) viewer.send('{"type":"error","error":"Browser stream unavailable"}');
        }).finally(() => { state.refreshing = false; });
      };
      viewer.on("message", async (raw) => {
        let message;
        try { message = JSON.parse(raw.toString()); } catch { viewer.send('{"type":"error","error":"invalid JSON"}'); return; }
        if (message.type === "frame_ack") { state.inFlight = Math.max(0, state.inFlight - 1); deliver(viewer, state); return; }
        if (message.type === "refresh_frame") { refresh(); return; }
        if (message.type === "done") { await finish("done"); return; }
        const part = diagnosticPart(message);
        const page = stream.activePage();
        const marker = page.marker;
        const press = message.type === "mouse" && message.action === "press";
        const release = message.type === "mouse" && message.action === "release";
        // A release can arrive after the popup has changed even when the new
        // image is already on the wire. Match the gesture for every viewer,
        // including connections that didn't opt into diagnostic receipts.
        const stale = state.sentMarker !== marker || page.lost ||
          (message.view !== undefined && message.view !== state.view) ||
          (release && state.pressMarker !== undefined && state.pressMarker !== marker);
        if (press) state.pressMarker = stale ? null : marker;
        if (release) state.pressMarker = undefined;
        const result = (stage) => {
          if (!part || viewer.readyState !== 1) return;
          const currentPage = stream.activePage();
          viewer.send(JSON.stringify({ type: "input_trace", part, stage,
            targetChanged: Boolean(stale || currentPage.marker !== marker || page.lost),
            dialog: Boolean(page?.dialogOpen || currentPage?.dialogOpen) }));
        };
        let failedStage = "rejected";
        result("received");
        if (stale) {
          // Don't queue a gesture for a future frame or replay it on a new tab.
          result("rejected");
          if (message.type !== "mouse" || message.action !== "move")
            viewer.send('{"type":"error","error":"Browser page changed before input"}');
          return;
        }
        try {
          await stream.input(message, part ? () => { failedStage = "timeout"; } : undefined);
          result("accepted");
        } catch (error) {
          result(failedStage);
          viewer.send(JSON.stringify({ type: "error", error: String(error.message || error) }));
        }
      });
      viewer.send(JSON.stringify({ type: "ready", url: options.url, capabilities: ["refresh_frame", "input_trace", "frame_target"] }));
      if (frame) viewer.send(JSON.stringify({ type: "viewport", width: frame.deviceWidth, height: frame.deviceHeight }));
      // Force a fresh frame for a late viewer.
      refresh();
    });
  });
  server.listen(options.port, options.host);
  const timer = setTimeout(() => finish("timeout"), options.timeout * 1000);
  timer.unref();
  for (const signal of ["SIGTERM", "SIGINT"]) process.on(signal, () => finish("stopped"));
  cdp.onClose?.(() => finish("browser_closed", 1));
  process.stderr.write(`[agent-in-chrome] live browser session on ${options.host}:${options.port}\n`);
}

const invokedDirectly = (() => {
  try { return Boolean(process.argv[1]) && fs.realpathSync(process.argv[1]) === fs.realpathSync(fileURLToPath(import.meta.url)); }
  catch { return false; }
})();
if (invokedDirectly) {
  main().catch((error) => {
    process.stdout.write(JSON.stringify({ status: "error", error: String(error.message || error) }) + "\n");
    process.exit(1);
  });
}
