import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import test from 'node:test';
import { once } from 'node:events';
import { mkdtemp, readFile, rm, access, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';
import { WebSocketServer } from 'ws';
import { CDPConnection } from './cdp.js';
import { PAGE_SCRIPT } from './page-script.js';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js';
import { fileURLToPath } from 'node:url';

async function websocketFixture(t, handler) {
  const server = new WebSocketServer({ host: '127.0.0.1', port: 0 });
  await once(server, 'listening');
  server.on('connection', (socket) => socket.on('message', (raw) => handler(JSON.parse(raw), socket)));
  const client = new CDPConnection(`ws://127.0.0.1:${server.address().port}`, { requestTimeoutMs: 300 });
  await client.connect();
  t.after(async () => {
    client.close();
    for (const socket of server.clients) socket.terminate();
    await new Promise((resolve) => server.close(resolve));
  });
  return client;
}


test('CDP close settles pending commands and event waiters immediately', async (t) => {
  const client = await websocketFixture(t, () => {});
  const command = client.send('Page.test');
  const event = client.once('Page.loadEventFired', { timeout: 30_000 });
  const rejected = assert.rejects(command, /closed/);
  client.close();
  await rejected;
  assert.equal(await event, null);
  assert.equal(client.pending.size, 0);
  assert.equal(client.listeners.size, 0);
});

test('CDP response stays bound to its requested session', async (t) => {
  const client = await websocketFixture(t, (request, socket) => {
    socket.send(JSON.stringify({ id: request.id, sessionId: 'different-tab', result: { secret: 'other tab' } }));
  });
  await assert.rejects(client.send('Runtime.evaluate', {}, 'expected-tab'), /session does not match/);
  assert.equal(client.pending.size, 0);
});

test('CDP cancellation ignores late responses and never replays dispatched commands', async (t) => {
  const requests = [];
  let deliver;
  const ready = new Promise((resolve) => { deliver = resolve; });
  const client = await websocketFixture(t, (request, socket) => {
    requests.push(request);
    if (requests.length === 1) { deliver({ request, socket }); return; }
    socket.send(JSON.stringify({ id: request.id, result: { accepted: true } }));
  });
  const abort = new AbortController();
  const first = client.send('Input.insertText', { text: 'only once' }, undefined, { signal: abort.signal });
  const delivered = await ready;
  abort.abort();
  await assert.rejects(first, { name: 'AbortError' });
  delivered.socket.send(JSON.stringify({ id: delivered.request.id, result: { late: true } }));
  assert.deepEqual(await client.send('Browser.getVersion'), { accepted: true });
  assert.equal(requests.filter((r) => r.method === 'Input.insertText').length, 1);
  assert.equal(client.pending.size, 0);
});

test('CDP session detach rejects only that target while other requests continue', async (t) => {
  let signalDetached;
  const detached = new Promise((resolve) => { signalDetached = resolve; });
  const client = await websocketFixture(t, (request, socket) => {
    if (request.sessionId === 'dead') {
      socket.send(JSON.stringify({ method: 'Target.detachedFromTarget', params: { sessionId: 'dead' } }));
      signalDetached();
    } else socket.send(JSON.stringify({ id: request.id, sessionId: request.sessionId, result: { alive: true } }));
  });
  const failed = assert.rejects(client.send('Runtime.evaluate', {}, 'dead'), /detached/);
  await detached;
  assert.deepEqual(await client.send('Runtime.evaluate', {}, 'alive'), { alive: true });
  await failed;
  assert.equal(client.pending.size, 0);
});

test('CDP timeout and aborted event waits clean up listeners', async (t) => {
  const client = await websocketFixture(t, () => {});
  await assert.rejects(client.send('Page.never'), /timed out/);
  const abort = new AbortController();
  const wait = client.once('Page.loadEventFired', { signal: abort.signal });
  abort.abort('explicit cancellation');
  await assert.rejects(wait, (error) => error === 'explicit cancellation');
  assert.equal(client.listeners.size, 0);
  assert.equal(client._closeHandlers.length, 0);
});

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

async function browserFixture(t) {
  const temporary = await mkdtemp(path.join(tmpdir(), 'openagent-browser-reliability-'));
  const profile = path.join(temporary, 'profile');
  const child = spawn(binary, ['--headless=new', '--no-first-run', '--no-default-browser-check',
    '--password-store=basic', '--use-mock-keychain',
    '--disable-background-networking', '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank'],
    { stdio: ['ignore', 'ignore', 'ignore'] });
  let client;
  t.after(async () => {
    client?.close();
    child.kill('SIGTERM');
    await Promise.race([once(child, 'close'), delay(2000)]);
    if (child.exitCode == null) child.kill('SIGKILL');
    await rm(temporary, { recursive: true, force: true });
  });
  let port;
  let endpoint;
  const deadline = Date.now() + 15_000;
  while (Date.now() < deadline) {
    if (child.exitCode != null) throw new Error(`Test browser exited: ${child.exitCode}`);
    try {
      const marker = (await readFile(path.join(profile, 'DevToolsActivePort'), 'utf8')).trim().split('\n');
      port = Number(marker[0]);
      endpoint = `ws://127.0.0.1:${port}${marker[1]}`;
      break;
    } catch { await delay(30); }
  }
  assert.ok(endpoint, 'isolated test browser started');
  client = new CDPConnection(endpoint);
  await client.connect();
  async function tab(html) {
    const { targetId } = await client.send('Target.createTarget', { url: 'about:blank' });
    const { sessionId } = await client.send('Target.attachToTarget', { targetId, flatten: true });
    await client.send('Page.enable', {}, sessionId);
    await client.send('Runtime.enable', {}, sessionId);
    await evaluate(sessionId, `document.body.innerHTML=${JSON.stringify(html)}`);
    await evaluate(sessionId, PAGE_SCRIPT);
    return sessionId;
  }
  async function evaluate(sessionId, expression) {
    const result = await client.send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }, sessionId);
    assert.equal(result.exceptionDetails, undefined, JSON.stringify(result.exceptionDetails));
    return result.result.value;
  }
  return { client, tab, evaluate, profile, port };
}

test('page helper ids cannot select a detached node or an element moved to another frame', { skip: !binary }, async (t) => {
  const { tab, evaluate } = await browserFixture(t);
  const a = await tab('<button>target</button>');
  const id = await evaluate(a, 'window.__openagentChrome.findElements("target").matches[0].id');
  assert.ok((await evaluate(a, `window.__openagentChrome.getPoint(${id})`)).x > 0);
  assert.deepEqual(await evaluate(a, 'window.__openagentChrome.getPoint("__proto__")'), { error: 'gone' });
  await evaluate(a, `window.saved=document.querySelector('button');
    const frame=document.createElement('iframe');document.body.append(frame);
    frame.contentDocument.body.appendChild(frame.contentDocument.adoptNode(saved));`);
  assert.deepEqual(await evaluate(a, `window.__openagentChrome.getPoint(${id})`), { error: 'gone' });
});

test('real Chromium form_input rejects ambiguity and invalid targets without false success', { skip: !binary }, async (t) => {
  const { tab, evaluate } = await browserFixture(t);
  const session = await tab('<form aria-label="pair"><input value="one"><input value="two"></form>' +
    '<input aria-label="locked" readonly value="original"><select aria-label="choice"><option value="a">Alpha</option></select>' +
    '<button>not a field</button><input type="checkbox" aria-label="toggle">');
  const check = (expression) => evaluate(session, expression);
  const refs = await check(`Object.fromEntries(Object.entries({form:["pair","form"],locked:["locked","textbox"],select:["choice","combobox"],
    button:["not a field","button"],toggle:["toggle","checkbox"]}).map(([key,[query,role]])=>
    [key,window.__openagentChrome.findElements(query).matches.find(e=>e.role===role)?.id]))`);
  for (const [name, value] of [['form', 'changed'], ['locked', 'changed'], ['select', 'missing'], ['button', 'changed'], ['toggle', 'maybe']]) {
    assert.ok(refs[name], name);
    const result = await check(`window.__openagentChrome.setFormValue(${refs[name]},${JSON.stringify(value)})`);
    assert.ok(result.error && result.error !== 'gone', name);
  }
  assert.match((await check(`window.__openagentChrome.setFormValue(${refs.select},"missing")`)).error, /Alpha/, 'the error lists the valid options');
  assert.deepEqual(await check('Array.from(document.querySelectorAll("input")).map(e=>e.value)'), ['one', 'two', 'original', 'on']);
  assert.equal(await check('document.querySelector("select").value'), 'a');
  assert.ok((await check(`window.__openagentChrome.setFormValue(${refs.select},"Alpha")`)).success);
  assert.ok((await check(`window.__openagentChrome.setFormValue(${refs.toggle},true)`)).success);
  assert.equal(await check('document.querySelector("[type=checkbox]").checked'), true);
  assert.deepEqual((await check('window.__openagentChrome.findElements("   ")')).matches, []);
});

test('real Chromium find returns the control and not the containers around it', { skip: !binary }, async (t) => {
  const { tab, evaluate } = await browserFixture(t);
  const session = await tab('<div>'.repeat(35) + '<button>Find action</button>' + '</div>'.repeat(35));
  const { matches } = await evaluate(session, 'window.__openagentChrome.findElements("Find action")');
  assert.equal(matches[0].role, 'button');
  assert.equal(matches[0].name, 'Find action');
});


async function supervisedBrowserMcp(profile, port, nodeArgs = []) {
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [...nodeArgs, fileURLToPath(new URL('./mcp-server.js', import.meta.url))],
    env: { ...process.env, OPENAGENT_CHROME_PROFILE_DIR: profile,
      OPENAGENT_CHROME_CDP_PORT: String(port), OPENAGENT_BROWSER_EXTERNAL: '1' },
    stderr: 'pipe',
  });
  const client = new Client({ name: 'browser-reliability-test', version: '1' });
  await client.connect(transport);
  return client;
}

test('real MCP tools propagate cancellation and stale-ref errors without replacing the supervised browser', { skip: !binary }, async (t) => {
  const { profile, port } = await browserFixture(t);
  const client = await supervisedBrowserMcp(profile, port);
  t.after(() => client.close());
  const created = await client.callTool({ name: 'tabs_create_mcp', arguments: {} });
  assert.equal(created.isError, undefined, JSON.stringify(created));
  const tabId = Number(created.content[0].text.match(/Tab ID: (\d+)/)[1]);
  const set = await client.callTool({ name: 'javascript_tool', arguments: {
    tabId, action: 'javascript_exec', text: 'document.body.innerHTML="<button>Unique action</button>"' } });
  assert.equal(set.isError, undefined, JSON.stringify(set));
  const simultaneous = await Promise.all([1, 2].map(() => client.callTool({
    name: 'read_page', arguments: { tabId, filter: 'interactive' }
  })));
  assert.ok(simultaneous.every((result) => !result.isError), JSON.stringify(simultaneous));
  const stale = await client.callTool({ name: 'computer', arguments: { tabId, action: 'left_click', ref: 'ref_from_another_document' } });
  assert.equal(stale.isError, true);
  assert.equal(stale.structuredContent.error.code, 'stale_ref');
  const abort = new AbortController();
  const wait = client.callTool({ name: 'computer', arguments: { tabId, action: 'wait', duration: 20 } }, undefined, { signal: abort.signal });
  await delay(100);
  abort.abort();
  await assert.rejects(wait, /abort/i);
  const read = await client.callTool({ name: 'get_page_text', arguments: { tabId } });
  assert.equal(read.isError, undefined, JSON.stringify(read));
  assert.match(read.content[0].text, /Unique action/);
  const started = Date.now();
  const zero = await client.callTool({ name: 'computer', arguments: { tabId, action: 'wait', duration: 0 } });
  assert.equal(zero.isError, undefined, JSON.stringify(zero));
  assert.match(zero.content[0].text, /Waited 0s/);
  assert.ok(Date.now() - started < 1000, 'explicit zero wait is preserved');
});


test('a restarted MCP controller requires rediscovery of tab handles in the retained profile', { skip: !binary }, async (t) => {
  const { client: cdp, evaluate, profile, port, tab } = await browserFixture(t);
  const listTabs = async (client) => {
    const result = await client.callTool({ name: 'tabs_context_mcp', arguments: {} });
    assert.equal(result.isError, undefined, JSON.stringify(result));
    return JSON.parse(result.content[0].text.split('\n\n', 1)[0]).availableTabs;
  };
  const original = await supervisedBrowserMcp(profile, port);
  t.after(() => original.close());
  const originalTabs = await listTabs(original);
  assert.equal(originalTabs.length, 1);
  const oldHandle = originalTabs[0].tabId;
  const { targetInfos } = await cdp.send('Target.getTargets');
  const oldTarget = targetInfos.find((item) => item.type === 'page').targetId;
  await original.close();

  const replacement = await tab('<title>Replacement fixture</title><p>Retained profile, new page</p>');
  assert.equal(await evaluate(replacement, 'document.title'), 'Replacement fixture');
  await cdp.send('Target.closeTarget', { targetId: oldTarget });
  const restarted = await supervisedBrowserMcp(profile, port);
  t.after(() => restarted.close());
  const stale = await restarted.callTool({ name: 'get_page_text', arguments: { tabId: oldHandle } });
  assert.equal(stale.isError, true, 'the old handle must never resolve to the replacement page');
  assert.equal(stale.structuredContent.error.code, 'tab_not_found');
  const fresh = (await listTabs(restarted)).find((item) => item.title === 'Replacement fixture');
  assert.ok(fresh);
  assert.notEqual(fresh.tabId, oldHandle);
  const read = await restarted.callTool({ name: 'get_page_text', arguments: { tabId: fresh.tabId } });
  assert.equal(read.isError, undefined, JSON.stringify(read));
  assert.match(read.content[0].text, /Retained profile, new page/);
});

test('supervised MCP waits for its exact profile without launching or closing a browser', async (t) => {
  const profile = await mkdtemp(path.join(tmpdir(), 'openagent-browser-supervision-'));
  t.after(() => rm(profile, { recursive: true, force: true }));
  const spawnGuard = path.join(profile, 'block-child-process.cjs');
  await writeFile(spawnGuard, `
    const fs = require('node:fs');
    const childProcess = require('node:child_process');
    childProcess.spawn = () => {
      fs.writeFileSync(${JSON.stringify(path.join(profile, 'launch-attempt'))}, 'attempted to launch a browser');
      throw new Error('Browser launches are forbidden in this fixture');
    };
    // Hold the JavaScript close notification after the socket is already
    // closed. This makes the supervisor transition race reproducible.
    const fixtureRequire = require('node:module').createRequire(${JSON.stringify(fileURLToPath(import.meta.url))});
    const WebSocket = fixtureRequire('ws');
    const emit = WebSocket.prototype.emit;
    WebSocket.prototype.emit = function(event, ...args) {
      if (event === 'close') {
        setTimeout(() => emit.call(this, event, ...args), 1000);
        return true;
      }
      return emit.call(this, event, ...args);
    };
    require('node:module').syncBuiltinESMExports();
  `);

  const endpointPath = '/devtools/browser/supervised-fixture';
  let endpoint;
  const server = createServer((request, response) => {
    assert.equal(request.url, '/json/version');
    response.setHeader('Content-Type', 'application/json');
    response.end(JSON.stringify({ Browser: 'fixture-browser', webSocketDebuggerUrl: endpoint }));
  });
  const sockets = new WebSocketServer({ server, path: endpointPath });
  const methods = [];
  sockets.on('connection', (socket) => {
    socket.on('message', (raw) => {
      const { id, method } = JSON.parse(raw);
      methods.push(method);
      const result = method === 'Target.getTargets'
        ? { targetInfos: [{ targetId: 'fixture-page', type: 'page', title: 'Exact fixture profile', url: 'about:blank' }] }
        : {};
      socket.send(JSON.stringify({ id, result }));
    });
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const port = server.address().port;
  t.after(async () => {
    for (const socket of sockets.clients) socket.terminate();
    await new Promise((resolve) => sockets.close(resolve));
    await new Promise((resolve) => server.close(resolve));
  });
  const client = await supervisedBrowserMcp(profile, port, ['--require', spawnGuard]);
  t.after(() => client.close());
  const listTabs = () => client.callTool({ name: 'tabs_context_mcp', arguments: {} });
  const marker = path.join(profile, 'DevToolsActivePort');
  const unavailable = await listTabs();
  assert.equal(unavailable.structuredContent?.error?.code, 'configured_browser_unavailable', JSON.stringify(unavailable));
  endpoint = `ws://127.0.0.1:${port}${endpointPath}`;
  await writeFile(marker, `${port}\n/devtools/browser/different-profile\n`);
  const mismatched = await listTabs();
  assert.equal(mismatched.structuredContent?.error?.code, 'configured_browser_unavailable', JSON.stringify(mismatched));
  assert.deepEqual(methods, []);

  await writeFile(marker, `${port}\n${endpointPath}\n`);
  const recovered = await listTabs();
  assert.equal(recovered.isError, undefined, JSON.stringify(recovered));
  assert.match(recovered.content[0].text, /Exact fixture profile/);
  const previous = JSON.parse(recovered.content[0].text.split('\n\n', 1)[0]).availableTabs[0].tabId;
  await client.close();
  assert.ok(methods.includes('Target.getTargets'));

  const restarted = await supervisedBrowserMcp(profile, port, ['--require', spawnGuard]);
  t.after(() => restarted.close());
  const stale = await restarted.callTool({ name: 'get_page_text', arguments: { tabId: previous } });
  assert.equal(stale.structuredContent?.error?.code, 'tab_not_found', JSON.stringify(stale));
  assert.ok(!methods.includes('Target.attachToTarget'));

  await rm(marker);
  endpoint = undefined;
  await Promise.all([...sockets.clients].map((socket) => {
    const closed = once(socket, 'close');
    socket.close(1001, 'supervised fixture stopped');
    return closed;
  }));
  const stopped = await restarted.callTool({ name: 'tabs_context_mcp', arguments: {} });
  assert.equal(stopped.structuredContent?.error?.code, 'configured_browser_unavailable', JSON.stringify(stopped));
  await restarted.close();
  assert.ok(!methods.includes('Browser.close'));
  await assert.rejects(access(path.join(profile, 'launch-attempt')), { code: 'ENOENT' });
});

test('real Chromium element coordinates reject an intercepted or disabled target', { skip: !binary }, async (t) => {
  const { tab, evaluate } = await browserFixture(t);
  const session = await tab('<button style="position:fixed;left:20px;top:20px;width:100px;height:40px">Original</button>');
  const id = await evaluate(session, 'window.__openagentChrome.findElements("Original").matches[0].id');
  const point = () => evaluate(session, `window.__openagentChrome.getPoint(${id})`);
  assert.equal((await point()).error, undefined);
  await evaluate(session, 'const overlay=document.createElement("div");overlay.id="cover";overlay.style="position:fixed;inset:0;z-index:9999;background:white";document.body.append(overlay)');
  assert.match((await point()).error, /covered by/);
  await evaluate(session, 'document.querySelector("div").remove();document.querySelector("button").disabled=true');
  assert.match((await point()).error, /disabled/);
});

test('one observation per action on a background tab preserves focus and never replays input', { skip: !binary }, async (t) => {
  const { profile, port } = await browserFixture(t);
  const client = await supervisedBrowserMcp(profile, port);
  t.after(() => client.close());
  const call = (name, args) => client.callTool({ name, arguments: args });
  const primary = JSON.parse((await call('tabs_context_mcp', {})).content[0].text.split('\n\n')[0]).availableTabs[0].tabId;
  const tabId = Number((await call('tabs_create_mcp', {})).content[0].text.match(/Tab ID: (\d+)/)[1]);
  const script = async (text, id=tabId) => (await call('javascript_tool', { tabId:id, action:'javascript_exec', text })).content[0].text;
  const active = await script('document.visibilityState',primary);
  assert.match(active, /visible/);
  const fixture = '<h1>Search</h1><input aria-label="Input" type="password" oninput="document.querySelector(\'h1\').textContent=\'Ready\'">' +
    '<button onclick="this.textContent=\'Submitted\'; window.count=(window.count||0)+1">Submit</button>' +
    '<a href="/?code=private">More</a>' + '<div><a href="/long/details/12345">More details</a></div>'.repeat(500);
  await script('document.body.innerHTML='+JSON.stringify(fixture));
  const read = async (filter) => (await call('read_page', { tabId, filter })).content[0].text;
  const before = await read('all');
  const controls = await read('compact');
  const field = controls.match(/textbox "Input".*?\[([0-9a-z]+_\d+)\]/)[1];
  const submit = controls.match(/button "Submit" \[([0-9a-z]+_\d+)\]/)[1];
  assert.ok(controls.length < before.length / 5);
  const action = async (name, args) => {
    const value = await call(name, { tabId, observe:'compact', ...args });
    assert.ok(!value.isError, JSON.stringify(value));
    assert.deepEqual(value.content.map(c=>c.type), ['text']);
    assert.doesNotMatch(value.content[0].text, /private|sensitive/);
    return value.content[0].text;
  };
  const entered = await action('form_input', { ref:field, value:'sensitive' });
  assert.match(entered, /Ready/);
  const start = Date.now();
  const clicked = await action('computer', { action:'left_click', ref:submit });
  assert.match(clicked, /Submitted/);
  assert.match(await script('window.count'), /1/);
  const scrolled = await action('computer', {action:'scroll', coordinate:[80,85], scroll_amount:3});
  assert.match(scrolled, /Viewport .*y=300\//);
  const elapsed = Date.now() - start;
  t.diagnostic('Background click, count read and scroll with observations in ' + elapsed + ' ms');
  assert.ok(elapsed < 3000, 'does not block on hidden compositor input');
  const captured = await call('computer', { tabId, action:'screenshot' });
  assert.equal(captured.content[1]?.type, 'image', captured.content[0].text);
  assert.equal(await script('document.visibilityState', primary), active);
  t.diagnostic('Viewport / full view bytes: ' + Buffer.byteLength(controls) + ' / ' + Buffer.byteLength(before));
  await script('window.__openagentChrome.snapshot=()=>{throw new Error("read failed")};window.scrollTo(0,0)');
  const failedRead = await action('computer', { action:'left_click', ref:submit });
  assert.match(failedRead, /Observation unavailable.*Do not repeat/);
  assert.match(await script('window.count'), /2/);
  const invalid = await call('computer', { tabId, observe:'compact', action:'left_click', ref:'unknown' });
  assert.equal(invalid.isError, true);
  assert.match(await script('window.count'), /2/);
  const stale = await call('computer', { tabId, action:'left_click', ref:'unknown', coordinate:[80,85] });
  assert.equal(stale.isError, true);
  await script('window.count=0;document.body.innerHTML=' + JSON.stringify(
    '<button onmousemove="this.replaceWith(this.cloneNode(true))" onclick="window.count++">Moving</button>'
  ), primary);
  const tree = await call('read_page', { tabId:primary, filter:'compact' });
  const changing = tree.content[0].text.match(/Moving" \[([0-9a-z]+_\d+)\]/)[1];
  const hover = await call('computer', { tabId:primary, action:'left_click', ref:changing, observe:'compact' });
  assert.equal(hover.isError, true);
  assert.match(hover.content[0].text, /changed during hover/);
  assert.equal(await script('window.count',primary), '0');
});

test('compact navigation observes the committed DOM before media finishes, including history', { skip: !binary }, async (t) => {
  const { profile, port } = await browserFixture(t);
  const server = createServer((request, response) => {
    if (request.url === '/pending') return;
    response.setHeader('content-type', 'text/html');
    response.end('<h1>Loaded</h1><img src="/pending"><button>Action</button><div id="next"></div>');
  });
  server.listen(0,'127.0.0.1');
  await once(server, 'listening');
  t.after(async () => { server.closeAllConnections(); await new Promise(resolve => server.close(resolve)); });
  const client = await supervisedBrowserMcp(profile, port);
  t.after(() => client.close());
  const tabId = Number((await client.callTool({ name:'tabs_create_mcp', arguments:{} })).content[0].text.match(/Tab ID: (\d+)/)[1]);
  const target = 'http://127.0.0.1:' + server.address().port + '/?token=redacted';
  for (const url of [target, target+'#next', 'back']) {
    const start = Date.now();
    const result = await client.callTool({ name:'navigate', arguments:{ tabId, url, observe:'compact' }});
    assert.ok(!result.isError, JSON.stringify(result));
    assert.match(result.content[0].text, /button "Action"/);
    assert.doesNotMatch(result.content[0].text, /redacted/);
    assert.ok(Date.now()-start < 3000, 'does not await load or a same-document timeout');
  }
});
