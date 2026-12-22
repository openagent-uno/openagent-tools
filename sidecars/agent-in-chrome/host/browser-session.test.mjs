import assert from 'node:assert/strict';
import test from 'node:test';
import http from 'node:http';
import { once } from 'node:events';
import { access, mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';
import WebSocket from 'ws';
import { authorized, createLiveStream, diagnosticPart, inputCommands, parseArgs } from './browser-session.js';
import { CDPConnection } from './cdp.js';

const here = path.dirname(fileURLToPath(import.meta.url));
const TOKEN = 'live-view-token-for-tests-0123456789abcdef';

async function existingBrowserBinary() {
  for (const candidate of [process.env.OPENAGENT_TEST_CHROME_BINARY,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome']) {
    if (!candidate) continue;
    try { await access(candidate); return candidate; } catch {}
  }
  return null;
}
const binary = await existingBrowserBinary();
const idleMs = Number(process.env.OPENAGENT_TEST_LIVE_IDLE_MS ?? 1000);

test('diagnostic opt-in recognizes only a pointer phase or a special-key command', () => {
  assert.equal(diagnosticPart({ type: 'mouse', action: 'press', trace: 'first' }), 'first');
  assert.equal(diagnosticPart({ type: 'mouse', action: 'release', trace: 'last' }), 'last');
  assert.equal(diagnosticPart({ type: 'key', key: 'Tab', trace: 'single' }), 'single');
  assert.equal(diagnosticPart({ type: 'mouse', action: 'move', trace: 'first' }), undefined);
  assert.equal(diagnosticPart({ type: 'text', text: 'fixture', trace: 'single' }), undefined);
});

test('arguments are bounded and only http(s) start pages are accepted', () => {
  assert.deepEqual(
    { ...parseArgs(['--url', 'https://example.com/login', '--listen', '0.0.0.0:9300', '--timeout', '600']) },
    { url: 'https://example.com/login', listen: '0.0.0.0:9300', timeout: 600, quality: 60, maxWidth: 1280, inFlight: 2, host: '0.0.0.0', port: 9300 },
  );
  assert.throws(() => parseArgs(['--url', 'file:///etc/passwd']), /http/);
  assert.throws(() => parseArgs(['--timeout', '5']), /timeout/);
  assert.throws(() => parseArgs(['--listen', 'nope']), /host:port/);
  assert.throws(() => parseArgs(['--quality', '100']), /quality/);
  assert.throws(() => parseArgs(['--frames-in-flight', '9']), /in-flight/);
});

test('the live view requires the exact bearer token', () => {
  assert.equal(authorized(`Bearer ${TOKEN}`, TOKEN), true);
  assert.equal(authorized(`Bearer ${TOKEN}x`, TOKEN), false);
  assert.equal(authorized(undefined, TOKEN), false);
});

test('viewer input maps normalized coordinates and rejects unsafe messages', () => {
  const frame = { deviceWidth: 1000, deviceHeight: 500 };
  assert.deepEqual(inputCommands({ type: 'mouse', action: 'press', x: 0.5, y: 0.2 }, frame),
    [['Input.dispatchMouseEvent', { type: 'mousePressed', x: 500, y: 100, button: 'left', clickCount: 1 }]]);
  assert.deepEqual(inputCommands({ type: 'text', text: 'ciao' }, frame), [['Input.insertText', { text: 'ciao' }]]);
  const [enterDown, enterUp] = inputCommands({ type: 'key', key: 'Enter' }, frame);
  assert.deepEqual(enterDown, ['Input.dispatchKeyEvent', {
    type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, modifiers: 0, text: '\r',
  }]);
  assert.equal(enterUp[1].type, 'keyUp');
  const [[, modifiedEnter]] = inputCommands({ type: 'key', key: 'Enter', ctrl: true }, frame);
  assert.equal(modifiedEnter.type, 'rawKeyDown');
  assert.equal(modifiedEnter.modifiers, 2);
  assert.equal(modifiedEnter.text, undefined);
  assert.equal(inputCommands({ type: 'key', key: 'Tab' }, frame)[0][1].type, 'rawKeyDown');
  assert.throws(() => inputCommands({ type: 'mouse', action: 'press', x: 2, y: 0 }, frame), /0-1/);
  assert.throws(() => inputCommands({ type: 'navigate', url: 'javascript:alert(1)' }, frame), /http/);
  assert.throws(() => inputCommands({ type: 'key', key: 'F13' }, frame), /special key/);
  assert.throws(() => inputCommands({ type: 'eval', code: '1' }, frame), /unsupported/);
});

// Drive real CDP listener ordering without depending on how quickly the OS
// closes a popup or how long a broken renderer takes to signal detachment.
async function fixtureStream({ delayFirstFrame = false } = {}) {
  const cdp = new CDPConnection('ws://unused');
  const emit = (method, params, sessionId) => cdp._onMessage(JSON.stringify({ method, params, sessionId }));
  const home = { type: 'page', targetId: 'home' };
  const popup = { type: 'page', targetId: 'popup', openerId: 'home' };
  const calls = [], frames = [], errors = [];
  let serial = 0;
  const image = (session) => emit('Page.screencastFrame', {
    sessionId: 7, data: session, metadata: { deviceWidth: 840, deviceHeight: 610 },
  }, session);
  const api = { cdp, emit, home, popup, calls, frames, errors, image };
  cdp.send = async (method, params, session, options) => {
    calls.push({ method, params, session });
    if (api.hook) await api.hook(method, params, session, options);
    if (method === 'Target.getTargets') return { targetInfos: [home, { type: 'page', targetId: 'other' }] };
    if (method === 'Target.attachToTarget') return { sessionId: params.targetId + ++serial };
    if (method === 'Page.startScreencast') {
      if (!delayFirstFrame) image(session);
      delayFirstFrame = false;
    }
    return {};
  };
  const stream = createLiveStream(cdp, { format: 'jpeg', maxWidth: 640 }, {
    onFrame: (frame) => frames.push(frame.data), onPage: () => {}, onError: (err) => errors.push(err),
  });
  await stream.open(home, 'about:blank');
  assert.equal(calls.find((call) => call.method === 'Page.navigate').params.url, 'about:blank');
  return Object.assign(api, { stream });
}

test('a late initial frame does not block navigation or a viewer refresh', async () => {
  const f = await fixtureStream({ delayFirstFrame: true });
  assert.deepEqual(f.frames, []);
  await f.stream.refresh();
  assert.deepEqual(f.frames, ['home1']);
  assert.deepEqual(f.errors, []);
});

test('a document change during popup startup waits for a new frame', async () => {
  const f = await fixtureStream();
  const send = f.cdp.send;
  f.cdp.send = async (method, params, session, options) => {
    const result = await send(method, params, session, options);
    if (method === 'Page.startScreencast' && session === 'popup2')
      f.emit('Page.frameNavigated', { frame: { url: 'about:blank' } }, session);
    return result;
  };
  f.emit('Target.targetCreated', { targetInfo: f.popup });
  await delay(0);
  assert.equal(f.stream.activePage().targetId, 'home');
  f.image('popup2');
  await delay(0);
  assert.equal(f.stream.activePage().targetId, 'popup');
  assert.equal(f.frames.at(-1), 'popup2');
});

test('a popup closing during attach or before its first frame leaves the opener live', async () => {
  for (const failAt of ['Target.attachToTarget', 'Page.enable', 'Page.startScreencast']) {
    const f = await fixtureStream();
    f.hook = (method) => {
      if (method === failAt) {
        f.emit('Target.targetDestroyed', { targetId: 'popup' });
        throw new Error('popup closed');
      }
    };
    f.emit('Target.targetCreated', { targetInfo: f.popup });
    await delay(0);
    f.image('home1');
    await f.stream.input({ type: 'mouse', action: 'press', x: 0.3, y: 0.2 });
    assert.equal(f.calls.at(-1).session, 'home1');
    assert.equal(f.calls.some((c) => c.method === 'Page.stopScreencast'), false);
    assert.deepEqual(f.frames, ['home1', 'home1']);
    assert.deepEqual(f.errors, []);
    assert.equal(f.cdp.listeners.has('popup2:Page.screencastFrame'), false);
    assert.equal(f.cdp._closeHandlers.length, 0);
  }
});

test('popup closure prefers its opener and ignores stale frames and delayed detach events', async () => {
  const f = await fixtureStream();
  f.emit('Target.targetCreated', { targetInfo: f.popup });
  await delay(0);
  f.image('home1');
  f.emit('Target.detachedFromTarget', { sessionId: 'home1' });
  f.emit('Target.targetDestroyed', { targetId: 'popup' });
  f.emit('Target.detachedFromTarget', { sessionId: 'popup2' });
  await delay(0);
  f.image('popup2');
  assert.deepEqual(f.frames, ['home1', 'popup2', 'home3']);
  assert.equal(f.calls.at(-1).session, 'popup2', 'ack on source session only');
  assert.deepEqual(f.errors, []);
});

test('coalesced refresh repairs a failed restart and failed input is never replayed', async () => {
  const f = await fixtureStream();
  f.hook = (method, _, session) => {
    if (method === 'Page.startScreencast' && session === 'home1') throw new Error('detached');
    if (method === 'Input.dispatchMouseEvent') throw new Error('unknown outcome');
  };
  await Promise.all([f.stream.refresh(), f.stream.refresh()]);
  assert.deepEqual(f.frames, ['home1', 'home2']);
  assert.equal(f.calls.filter((c) => c.method === 'Page.getLayoutMetrics').length, 1);
  assert.equal(f.cdp.listeners.has('home1:Page.screencastFrame'), false);
  assert.equal(f.cdp._closeHandlers.length, 0);
  await assert.rejects(f.stream.input({ type: 'mouse', action: 'release', x: 0.4, y: 0.5 }), /could not be confirmed/);
  await delay(0);
  assert.deepEqual(f.frames, ['home1', 'home2', 'home3']);
  assert.equal(f.calls.filter((c) => c.method === 'Input.dispatchMouseEvent').length, 1);
  assert.deepEqual(f.errors, []);
});

async function browserFixture(t, startPath, inFlight) {
  const site = http.createServer((request, response) => {
    response.writeHead(200, { 'Content-Type': 'text/html' });
    const form = (prefix = '') => `<title>Form</title>
        <form>
          <label>Test value <input id="${prefix}value"></label>
          <button type="button" id="${prefix}continue">Continue</button>
          <button type="submit" id="${prefix}submit">Submit</button>
        </form>
        <script>
          const field = document.getElementById('${prefix}value');
          window.activation = { clicks: 0, submissions: [] };
          document.getElementById('${prefix}continue').addEventListener('click', () => window.activation.clicks++);
          document.querySelector('form').addEventListener('submit', (event) => {
            event.preventDefault();
            window.activation.submissions.push(field.value);
          });
          field.focus();
        </script>`;
    const pages = {
      '/': '<title>Start</title><input id=q autofocus><a href="/next" style="display:block;width:100vw;height:100vh">go</a>',
      '/next': form(),
      '/embedded': '<title>Embedded form</title><iframe src="/embedded-form" title="Test form"></iframe>',
      '/embedded-form': form('embedded-'),
      '/controls': `<!doctype html><style>body{margin:0;display:flex}button{flex:1;height:100vh}</style>
        <button id=increment>Count</button><button id=flash>Brief popup</button><button id=launch>Open popup</button>
        <script>
          window.activation = { clicks: 0 };
          increment.onclick = () => { increment.textContent = String(++window.activation.clicks) };
          flash.onclick = () => { window.open('about:blank').close() };
          launch.onclick = () => { window.open('/popup') };
        </script>`,
      '/popup': '<body style="margin:0"><button style="width:100vw;height:100vh" onclick="window.close()">Close popup</button>',
    };
    response.end(pages[request.url] ?? '');
  });
  site.listen(0, '127.0.0.1'); await once(site, 'listening'); t.after(() => site.close());
  const origin = `http://127.0.0.1:${site.address().port}`;
  const profile = await mkdtemp(path.join(tmpdir(), 'oa-session-'));
  const livePort = 20000 + Math.floor(Math.random() * 20000);
  const child = spawn(process.execPath, [path.join(here, 'browser-session.js'), '--url', origin + startPath, '--listen', `127.0.0.1:${livePort}`, '--timeout', String(60 + Math.ceil(idleMs / 1000)), '--frames-in-flight', String(inFlight)], {
    env: { ...process.env, OPENAGENT_BROWSER_LIVE_TOKEN: TOKEN, OPENAGENT_CHROME_PROFILE_DIR: profile,
      OPENAGENT_CHROME_BINARY: binary, OPENAGENT_CHROME_CDP_PORT: String(livePort + 1), OPENAGENT_CHROME_HEADLESS: 'true' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = ''; child.stdout.on('data', (c) => (stdout += c));
  child.stderr.resume();
  const exited = once(child, 'exit');
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
    await exited;
    await rm(profile, { recursive: true, force: true });
  });

  async function connectViewer(autoAck = false) {
    for (let attempt = 0; attempt < 60; attempt += 1) {
      const candidate = new WebSocket(`ws://127.0.0.1:${livePort}/live`, { headers: { Authorization: `Bearer ${TOKEN}` } });
      const viewer = { socket: candidate, messages: [], frames: 0, firstFrame: null, autoAck };
      viewer.send = (input) => candidate.send(JSON.stringify(input));
      candidate.on('message', (raw, isBinary) => {
        if (isBinary) {
          viewer.frames += 1; viewer.firstFrame ??= raw; viewer.lastFrame = raw;
          if (viewer.autoAck) candidate.send('{"type":"frame_ack"}');
          return;
        }
        viewer.messages.push(JSON.parse(raw.toString()));
      });
      try {
        await once(candidate, 'open');
        t.after(() => candidate.terminate());
        return viewer;
      } catch {
        if (child.exitCode !== null) break;
        await delay(500);
      }
    }
    assert.fail('live view did not come up');
  }

  const waitFor = async (check, label) => {
    for (let i = 0; i < 100; i += 1) {
      const found = await check();
      if (found) return found;
      await delay(100);
    }
    throw new Error(`timed out waiting for ${label}`);
  };
  return { origin, livePort, connectViewer, waitFor, exited, output: () => stdout };
}

test('real Chromium live session refreshes static frames, follows popups and preserves Enter after reconnect', { skip: !binary, timeout: 90000 + idleMs }, async (t) => {
  const { origin, livePort, connectViewer, waitFor, exited, output } = await browserFixture(t, '/', 1);
  let viewer = await connectViewer();
  const rejected = new WebSocket(`ws://127.0.0.1:${livePort}/live`, { headers: { Authorization: 'Bearer wrong' } });
  await assert.rejects(once(rejected, 'open'), /401/);
  const send = (input) => viewer.socket.send(JSON.stringify(input));
  const key = (name, modifiers = {}) => send({ type: 'key', key: name, ...modifiers });
  const initialFrame = await waitFor(() => viewer.firstFrame, 'first frame');
  assert.ok(viewer.messages.find((m) => m.type === 'ready')?.capabilities.includes('refresh_frame'));
  assert.ok(initialFrame.subarray(0, 2).equals(Buffer.from([0xff, 0xd8])), 'binary JPEG frame');
  // Flow control: the click changes the page, but no new frame arrives before frame_ack.
  const before = viewer.frames;
  send({ type: 'mouse', action: 'press', x: 0.5, y: 0.6 });
  send({ type: 'mouse', action: 'release', x: 0.5, y: 0.6 });
  await waitFor(() => viewer.messages.some((m) => m.type === 'page' && m.url.endsWith('/next')), 'navigation after click');
  await delay(800);
  assert.equal(viewer.frames, before, 'frames must wait for frame_ack');
  const priorView = viewer.messages.findLast(m => m.type === 'frame_target').view;
  send({ type: 'key', key: 'Enter', view: priorView, trace: 'single' });
  await waitFor(() => viewer.messages.some(m => m.type === 'input_trace' &&
    m.stage === 'rejected' && m.targetChanged), 'key to the previous document rejected');
  await waitFor(() => viewer.messages.some(m => m.type === 'error'), 'stale key error');
  viewer.messages.length = 0;
  send({ type: 'frame_ack' });
  await waitFor(() => viewer.frames > before, 'frame after acknowledgement');
  assert.equal(viewer.frames, before + 1, 'ack releases exactly the latest frame');
  assert.notEqual(viewer.messages.findLast(m => m.type === 'frame_target').view, priorView);

  // Inspect the fixture's DOM and effects. All user input goes through the live viewer.
  const version = await fetch(`http://127.0.0.1:${livePort + 1}/json/version`);
  const observer = new CDPConnection((await version.json()).webSocketDebuggerUrl);
  await observer.connect();
  t.after(() => observer.close());
  const { targetInfos } = await observer.send('Target.getTargets');
  const target = targetInfos.find(({ type, url }) => type === 'page' && url === `${origin}/next`);
  assert.ok(target, 'locate the exact fixture tab');
  const { sessionId } = await observer.send('Target.attachToTarget', { targetId: target.targetId, flatten: true });
  const readState = async () => {
    const { result } = await observer.send('Runtime.evaluate', {
      expression: `(() => {
        const fixture = document.querySelector('iframe')?.contentDocument ?? document;
        return {
          focus: fixture.activeElement?.id,
          text: fixture.querySelector('form input')?.value,
          ...fixture.defaultView?.activation,
        };
      })()`,
      returnByValue: true,
    }, sessionId);
    return result.value;
  };
  const focusIs = async (id) => (await readState()).focus === id;
  await waitFor(() => focusIs('value'), 'initial form focus');
  send({ type: 'text', text: 'sample value' });
  await waitFor(async () => (await readState()).text === 'sample value', 'text at the focused input');
  key('Tab');
  await waitFor(() => focusIs('continue'), 'Tab focused the ordinary button');
  key('Enter');
  await waitFor(async () => (await readState()).clicks === 1, 'Enter activated the ordinary button');
  assert.deepEqual((await readState()).submissions, []);
  key('Tab');
  await waitFor(() => focusIs('submit'), 'Tab focused the submit button');

  viewer.autoAck = true;
  send({ type: 'frame_ack' });
  await delay(idleMs);
  const beforeRefresh = viewer.frames;
  send({ type: 'refresh_frame' });
  await waitFor(() => viewer.frames > beforeRefresh, 'same socket received a fresh frame after idle');
  assert.equal(await focusIs('submit'), true);
  assert.deepEqual((await readState()).submissions, []);
  const closed = once(viewer.socket, 'close');
  viewer.socket.close();
  await closed;
  viewer = await connectViewer(true);
  await waitFor(() => viewer.firstFrame, 'fresh frame after reconnect');
  assert.equal(await focusIs('submit'), true);
  assert.deepEqual((await readState()).submissions, [], 'reconnect never submits the form');
  key('Enter');
  await waitFor(async () => (await readState()).submissions.length, 'Enter submitted the preserved form');
  await delay(200);
  assert.deepEqual((await readState()).submissions, ['sample value'], 'one submit from one Enter after reconnect');

  key('Tab', { shift: true });
  await waitFor(() => focusIs('continue'), 'Shift-Tab moved back to the ordinary button');
  key('Tab', { shift: true });
  await waitFor(() => focusIs('value'), 'Shift-Tab moved back to the input');
  key('Enter');
  await waitFor(async () => (await readState()).submissions.length === 2, 'Enter in the input performed implicit submission');
  assert.deepEqual((await readState()).submissions, ['sample value', 'sample value']);

  send({ type: 'navigate', url: `${origin}/embedded` });
  await waitFor(() => focusIs('embedded-value'), 'form focus inside an iframe');
  send({ type: 'text', text: 'iframe value' });
  await waitFor(async () => (await readState()).text === 'iframe value', 'text at the focused iframe input');
  key('Tab');
  await waitFor(() => focusIs('embedded-continue'), 'Tab focused the iframe button');
  key('Tab');
  await waitFor(() => focusIs('embedded-submit'), 'Tab focused the iframe submit button');
  key('Enter');
  await waitFor(async () => (await readState()).submissions.length === 1, 'Enter submitted the iframe form');
  assert.deepEqual((await readState()).submissions, ['iframe value']);

  send({ type: 'navigate', url: `${origin}/controls` });
  await waitFor(async () => (await readState()).clicks === 0, 'static controls');
  await delay(400);
  for (let i = 0; i < 2; i++) {
    const count = viewer.frames;
    const image = viewer.lastFrame;
    send({ type: 'refresh_frame' });
    await waitFor(() => viewer.frames > count, 'fresh image of a static page');
    await delay(200);
    assert.equal(viewer.frames, count + 1);
    assert.ok(viewer.lastFrame.equals(image), 'same JPEG geometry and content');
  }
  const click = (x, traced = false) => {
    send({ type: 'mouse', action: 'press', x, y: 0.5, ...(traced ? { trace: 'first' } : {}) });
    send({ type: 'mouse', action: 'release', x, y: 0.5, ...(traced ? { trace: 'last' } : {}) });
  };
  const countClick = async (expected) => {
    const count = viewer.frames;
    click(0.15, expected === 1);
    await waitFor(async () => (await readState()).clicks === expected && viewer.frames > count, 'one visible click');
  };
  await countClick(1);
  await waitFor(() => viewer.messages.filter(message => message.type === 'input_trace').length === 4, 'four gesture receipts');
  for (const part of ['first', 'last']) {
    assert.deepEqual(viewer.messages.filter(message => message.type === 'input_trace' && message.part === part),
      ['received', 'accepted'].map(stage => ({ type: 'input_trace', part, stage, targetChanged: false, dialog: false })));
  }
  click(0.5);
  await delay(400);
  await countClick(2);
  const pages = async () => (await observer.send('Target.getTargets')).targetInfos.filter((t) => t.type === 'page');
  const hasPopup = async () => (await pages()).some((t) => t.url === `${origin}/popup` && t.attached);
  const beforePopup = viewer.frames;
  click(0.85);
  await waitFor(async () => await hasPopup() && viewer.frames > beforePopup, 'popup opened');
  await delay(200);
  click(0.5);
  await waitFor(async () => !(await pages()).some((t) => t.url === `${origin}/popup`), 'popup closed');
  await delay(300);
  await countClick(3);
  assert.equal(viewer.messages.some((m) => m.type === 'error'), false);

  send({ type: 'navigate', url: 'javascript:alert(1)' });
  await waitFor(() => viewer.messages.some((message) => message.type === 'error'), 'rejected navigation');
  send({ type: 'done' });
  const [code] = await exited;
  assert.equal(code, 0);
  assert.deepEqual(JSON.parse(output().trim().split('\n').pop()), { status: 'done' });
});

test('a stalled viewer gets the static popup after two lost acknowledgements and never clicks an unseen page', { skip: !binary, timeout: 40000 }, async (t) => {
  const { origin, livePort, connectViewer, waitFor, exited } = await browserFixture(t, '/controls', 2);
  const fast = await connectViewer(true);
  await waitFor(() => fast.firstFrame, 'first viewer');
  const version = await fetch(`http://127.0.0.1:${livePort + 1}/json/version`);
  const observer = new CDPConnection((await version.json()).webSocketDebuggerUrl);
  await observer.connect();
  t.after(() => observer.close());
  const popup = async () => (await observer.send('Target.getTargets')).targetInfos
    .find((target) => target.type === 'page' && target.url === origin + '/popup' && target.attached);
  const slow = await connectViewer();
  await waitFor(() => slow.frames > 0, 'second viewer');
  slow.send({ type: 'refresh_frame' });
  await waitFor(() => slow.frames === 2, 'two unacknowledged images');
  const previous = slow.lastFrame;
  const oldView = slow.messages.findLast(m => m.type === 'frame_target').view;
  const click = (viewer, x) => {
    viewer.send({ type: 'mouse', action: 'press', x, y: 0.5 });
    viewer.send({ type: 'mouse', action: 'release', x, y: 0.5 });
  };
  click(fast, 0.85);
  await waitFor(async () => await popup() && !fast.lastFrame.equals(previous), 'popup for the healthy viewer');
  await delay(250);
  assert.equal(slow.frames, 2);
  click(slow, 0.5); // This would close the popup if it were delivered.
  await waitFor(() => slow.messages.filter(m => m.type === 'error').length === 2, 'untraced stale gesture rejected');
  slow.send({ type: 'key', key: 'Enter', trace: 'single' });
  await waitFor(() => slow.messages.some(m => m.type === 'input_trace' && m.stage === 'rejected' && m.targetChanged), 'stale key rejected');
  assert.ok(await popup(), 'no action in the unseen popup');

  // No more frames, acknowledgements or refresh requests. Recovery needs its own wakeup.
  await waitFor(() => slow.frames === 3, 'latest image delivered without another paint');
  assert.ok(slow.lastFrame.equals(fast.lastFrame), 'the newest image, not the opener');
  assert.ok(await popup(), 'recovery never replays input');
  slow.send({ type: 'mouse', action: 'press', x: 0.5, y: 0.5, view: oldView });
  slow.send({ type: 'mouse', action: 'release', x: 0.5, y: 0.5, view: oldView });
  await waitFor(() => slow.messages.filter(m => m.type === 'error').length === 5, 'previously painted view refused');
  assert.ok(await popup(), 'the new frame is in flight but not yet drawn');
  slow.autoAck = true;
  slow.send({ type: 'frame_ack' });
  slow.send({ type: 'mouse', action: 'press', x: 0.5, y: 0.5 });
  await delay(150);
  const old = await popup();
  const prior = slow.lastFrame;
  await observer.send('Target.closeTarget', { targetId: old.targetId });
  await waitFor(() => slow.frames > 3 && !slow.lastFrame.equals(prior), 'opener restored');
  slow.send({ type: 'mouse', action: 'release', x: 0.15, y: 0.5, trace: 'last' });
  await waitFor(() => slow.messages.some(m => m.type === 'input_trace' && m.part === 'last'
    && m.stage === 'rejected' && m.targetChanged), 'release cannot cross targets');
  const restored = slow.lastFrame;
  click(slow, 0.15);
  await waitFor(() => !slow.lastFrame.equals(restored), 'a new gesture works after the return');
  slow.send({ type: 'done' });
  assert.equal((await exited)[0], 0);
});

test('a foreign host lock is cleared only when the host declares exclusive ownership', async (t) => {
  const { clearForeignProfileLock } = await import('./browser.js');
  const { symlink, readlink } = await import('node:fs/promises');
  const profile = await mkdtemp(path.join(tmpdir(), 'oa-lock-'));
  t.after(() => rm(profile, { recursive: true, force: true }));
  await symlink('old-pod-host-31', path.join(profile, 'SingletonLock'));
  await symlink('/tmp/x/SingletonSocket', path.join(profile, 'SingletonSocket'));
  delete process.env.OPENAGENT_CHROME_PROFILE_EXCLUSIVE;
  assert.equal(clearForeignProfileLock(profile, 'new-pod-host'), false);
  assert.equal(await readlink(path.join(profile, 'SingletonLock')), 'old-pod-host-31');
  process.env.OPENAGENT_CHROME_PROFILE_EXCLUSIVE = '1';
  t.after(() => { delete process.env.OPENAGENT_CHROME_PROFILE_EXCLUSIVE; });
  assert.equal(clearForeignProfileLock(profile, 'old-pod-host'), false, 'own host lock is left to Chromium');
  assert.equal(clearForeignProfileLock(profile, 'new-pod-host'), true);
  await assert.rejects(readlink(path.join(profile, 'SingletonLock')));
  await assert.rejects(readlink(path.join(profile, 'SingletonSocket')));
});

test('done leaves no profile lock behind and a second session reuses the profile', { skip: !binary, timeout: 120000 }, async (t) => {
  const profile = await mkdtemp(path.join(tmpdir(), 'oa-reuse-'));
  t.after(() => rm(profile, { recursive: true, force: true }));
  const { readlink } = await import('node:fs/promises');
  for (let round = 0; round < 2; round += 1) {
    const livePort = 20000 + Math.floor(Math.random() * 20000);
    const child = spawn(process.execPath, [path.join(here, 'browser-session.js'), '--url', 'about:blank', '--listen', `127.0.0.1:${livePort}`, '--timeout', '60'], {
      env: { ...process.env, OPENAGENT_BROWSER_LIVE_TOKEN: TOKEN, OPENAGENT_CHROME_PROFILE_DIR: profile, OPENAGENT_CHROME_BINARY: binary,
        OPENAGENT_CHROME_CDP_PORT: String(livePort + 1), OPENAGENT_CHROME_HEADLESS: 'true' }, stdio: ['ignore', 'pipe', 'pipe'] });
    t.after(() => { if (child.exitCode === null) child.kill('SIGKILL'); });
    let socket;
    for (let attempt = 0; attempt < 60 && !socket; attempt += 1) {
      await new Promise((r) => setTimeout(r, 500));
      try { const c = new WebSocket(`ws://127.0.0.1:${livePort}/live`, { headers: { Authorization: `Bearer ${TOKEN}` } }); await once(c, 'open'); socket = c; } catch {}
    }
    assert.ok(socket, `round ${round}: live view did not come up`);
    socket.send(JSON.stringify({ type: 'done' }));
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
    await assert.rejects(readlink(path.join(profile, 'SingletonLock')), `round ${round}: lock left behind`);
  }
});
