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
import { authorized, inputCommands, parseArgs } from './browser-session.js';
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

test('real Chromium session activates buttons and submits forms with Enter after reconnect', { skip: !binary, timeout: 90000 + idleMs }, async (t) => {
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
    };
    response.end(pages[request.url] ?? '');
  });
  site.listen(0, '127.0.0.1'); await once(site, 'listening'); t.after(() => site.close());
  const origin = `http://127.0.0.1:${site.address().port}`;
  const profile = await mkdtemp(path.join(tmpdir(), 'oa-session-'));
  const livePort = 20000 + Math.floor(Math.random() * 20000);
  const child = spawn(process.execPath, [path.join(here, 'browser-session.js'), '--url', `${origin}/`, '--listen', `127.0.0.1:${livePort}`, '--timeout', String(60 + Math.ceil(idleMs / 1000)), '--frames-in-flight', '1'], {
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

  async function connectViewer() {
    for (let attempt = 0; attempt < 60; attempt += 1) {
      const candidate = new WebSocket(`ws://127.0.0.1:${livePort}/live`, { headers: { Authorization: `Bearer ${TOKEN}` } });
      const viewer = { socket: candidate, messages: [], frames: 0, firstFrame: null };
      candidate.on('message', (raw, isBinary) => {
        if (isBinary) { viewer.frames += 1; viewer.firstFrame ??= raw; return; }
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

  let viewer = await connectViewer();
  const rejected = new WebSocket(`ws://127.0.0.1:${livePort}/live`, { headers: { Authorization: 'Bearer wrong' } });
  await assert.rejects(once(rejected, 'open'), /401/);

  const waitFor = async (check, label) => {
    for (let i = 0; i < 100; i += 1) {
      const found = await check();
      if (found) return found;
      await delay(100);
    }
    throw new Error(`timed out waiting for ${label}`);
  };
  const send = (input) => viewer.socket.send(JSON.stringify(input));
  const key = (name, modifiers = {}) => send({ type: 'key', key: name, ...modifiers });
  const initialFrame = await waitFor(() => viewer.firstFrame, 'first frame');
  assert.ok(initialFrame.subarray(0, 2).equals(Buffer.from([0xff, 0xd8])), 'binary JPEG frame');
  // Flow control: the click changes the page, but no new frame arrives before frame_ack.
  const before = viewer.frames;
  send({ type: 'mouse', action: 'press', x: 0.5, y: 0.6 });
  send({ type: 'mouse', action: 'release', x: 0.5, y: 0.6 });
  await waitFor(() => viewer.messages.some((m) => m.type === 'page' && m.url.endsWith('/next')), 'navigation after click');
  await delay(800);
  assert.equal(viewer.frames, before, 'frames must wait for frame_ack');
  send({ type: 'frame_ack' });
  await waitFor(() => viewer.frames > before, 'frame after acknowledgement');
  assert.equal(viewer.frames, before + 1, 'ack releases exactly the latest frame');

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

  await delay(idleMs);
  const closed = once(viewer.socket, 'close');
  viewer.socket.close();
  await closed;
  viewer = await connectViewer();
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

  send({ type: 'navigate', url: 'javascript:alert(1)' });
  await waitFor(() => viewer.messages.some((message) => message.type === 'error'), 'rejected navigation');
  send({ type: 'done' });
  const [code] = await exited;
  assert.equal(code, 0);
  assert.deepEqual(JSON.parse(stdout.trim().split('\n').pop()), { status: 'done' });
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
