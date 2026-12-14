import assert from 'node:assert/strict';
import { once } from 'node:events';
import { existsSync } from 'node:fs';
import { createServer } from 'node:http';
import { setTimeout as delay } from 'node:timers/promises';
import { test } from 'node:test';
import { chromium } from 'playwright';
import { InteractiveBrowser } from '../dist/interactive.js';
import { resolveChromiumExecutable } from '../dist/browser-executable.js';
import { fetchPublicPage, isNonPublicAddress } from '../dist/url-guard.js';

const hasBrowser = resolveChromiumExecutable() || existsSync(chromium.executablePath());
const realBrowser = hasBrowser ? test : test.skip;

async function fixture(t, options = {}) {
  const hits = [];
  const server = createServer((request, response) => {
    hits.push(request.url);
    if (request.url === '/pending') return;
    if (request.url === '/redirect') {
      response.writeHead(302, {location: 'http://[::1]:' + server.address().port + '/blocked'}).end();
      return;
    }
    response.setHeader('Content-Type', 'text/html');
    if (request.url === '/set') response.setHeader('Set-Cookie', 'test=stored; HttpOnly; Path=/');
    const state = request.headers.cookie ? 'existing session' : 'fresh session';
    response.end(`<body>
        <main>${state}</main>
        <input aria-label="Search" value="never-publish">
        <button onclick="this.innerText='Updated'">Show</button>
        <select aria-label="Choice"><option>One</option><option>Two</option></select>
        <script src="/redirect"></script>
      </body>`);
  });
  server.listen(0, '::');
  await once(server, 'listening');
  const browser = new InteractiveBrowser({
    maxSessions: 2,
    urlGuard: {
      isBlockedAddress: address => address !== '127.0.0.1' && isNonPublicAddress(address),
    },
    ...options,
  });
  t.after(async () => {
    await browser.close();
    server.closeAllConnections();
    server.close();
  });
  const base = 'http://127.0.0.1:' + server.address().port;
  return {browser, hits, base, open: path => ({action: 'open', url: base + path})};
}

test('rejects unsafe navigation, embedded credentials, arbitrary operations or forged authority before launch', async t => {
  const browser = new InteractiveBrowser();
  t.after(() => browser.close());
  t.mock.method(chromium, 'launch', () => assert.fail('Unexpected launch'));
  for (const url of ['https://127.0.0.1', 'file:///foo', 'https://guest:invalid@public.example']) {
    await assert.rejects(browser.call('a', {action: 'open', url}), {code: 'blocked_url'});
  }
  await assert.rejects(browser.call('a', {action: 'open', url: 'https://example.com', operator: true}),
    {code: 'browser_invalid'});
  await assert.rejects(browser.call('a', {action: 'eval', script: '1'}), {code: 'browser_invalid'});
  await assert.rejects(browser.call('a', {action: 'resume'}), {code: 'browser_operator_required'});
  await assert.rejects(browser.call('', {action: 'read'}), {code: 'browser_scope'});
});

test('cancelled DNS makes no late request and frees the slot', async t => {
  const urlGuard = { resolve: () => new Promise(() => {}) };
  const browser = new InteractiveBrowser({maxSessions: 1, urlGuard});
  t.after(() => browser.close());
  const gate = new AbortController();
  const access = browser.call('a', {action: 'open', url: 'https://public.example'}, gate.signal);
  const page = fetchPublicPage('https://public.example', {signal: gate.signal}, urlGuard);
  gate.abort();
  await Promise.all([access, page].map(promise => assert.rejects(promise, {name: 'AbortError'})));
  await assert.rejects(browser.call('b', {action: 'open', url: 'https://127.0.0.1'}), {code: 'blocked_url'});
});

realBrowser('fresh contexts, exact element refs, bounded concurrency, safe subresource redirects and process reuse', async t => {
  const launch = t.mock.method(chromium, 'launch');
  const {browser, open, hits} = await fixture(t);
  const a = browser.call('a', open('/set'));
  const b = browser.call('b', open('/start'));
  await assert.rejects(browser.call('a', open('/another')), {code: 'browser_busy'});
  await assert.rejects(browser.call('c', open('/another')), {code: 'browser_capacity'});
  const [first, second] = await Promise.all([a, b]);
  assert.match(second.text, /fresh session/);
  assert.equal(second.elements.find(row => row.role === 'select').options, undefined);
  assert.doesNotMatch(JSON.stringify(first), /never-publish/);
  const click = {action: 'click', ref: first.elements.find(row => row.name === 'Show').ref};
  await assert.rejects(browser.call('b', click), {code: 'browser_stale'});
  const clicked = await browser.call('a', click);
  assert.match(clicked.text, /Updated/);
  await assert.rejects(browser.call('a', click), {code: 'browser_stale'});
  const filled = await browser.call('a', {action: 'fill', ref: clicked.elements.find(row => row.name === 'Search').ref,
    value: 'private query'});
  assert.doesNotMatch(JSON.stringify(filled), /private query/);
  await browser.call('a', {action: 'select', ref: filled.elements.find(row => row.name === 'Choice').ref, value: 'Two'});
  const screenshot = await browser.call('a', {action: 'screenshot'});
  assert.equal(screenshot.image.mimeType, 'image/jpeg');
  assert.ok(screenshot.image.data.length > 100);
  assert.match((await browser.call('a', open('/read'))).text, /existing session/);
  assert.match((await browser.call('b', open('/read'))).text, /fresh session/);
  await browser.call('a', {action: 'close'});
  assert.match((await browser.call('c', open('/read'))).text, /fresh session/);
  assert.equal(launch.mock.callCount(), 2);
  assert.ok(launch.mock.calls.every(call => call.arguments[0].chromiumSandbox));
  await assert.rejects(browser.call('b', open('/redirect')), {code: 'blocked_url'});
  assert.ok(hits.includes('/redirect'));
  assert.ok(!hits.includes('/blocked'));
});

realBrowser('a pending browser navigation is cancelled and contexts expire on idle', async t => {
  const { browser, open, hits } = await fixture(t, {maxSessions: 1, idleMs: 100});
  const stop = new AbortController();
  const pending = browser.call('a', open('/pending'), stop.signal);
  const cancelled = assert.rejects(pending, {name: 'AbortError'});
  for (let i = 0; !hits.includes('/pending') && i < 100; ++i) await delay(50);
  assert.ok(hits.includes('/pending'));
  stop.abort();
  await cancelled;
  await browser.call('b', open('/ok'));
  await delay(300);
  await assert.rejects(browser.call('b', {action: 'read'}), {code: 'browser_closed'});
  await browser.close();
  await assert.rejects(browser.call('b', open('/ok')), {code: 'browser_closed'});
});

realBrowser('one user cannot reserve all browser sessions or close another user’s context', async t => {
  const {browser, open} = await fixture(t, {maxSessions: 3, maxSessionsPerUser: 1});
  const call = (user, scope, action, operator = false) => browser.call(scope, action, undefined, operator, user);
  const first = call('one', 'first', open('/set'));
  await assert.rejects(call('one', 'second', open('/read')), {code: 'browser_user_capacity'});
  await Promise.all([first, call('two', 'other', open('/start'))]);
  await assert.rejects(call('two', 'first', {action: 'close'}, true), {code: 'browser_scope'});
  assert.match((await call('one', 'first', open('/read'))).text, /existing session/);
  await call('one', 'first', {action: 'takeover'}, true);
  await assert.rejects(call('one', 'second', open('/read')), {code: 'browser_user_capacity'});
  await call('one', 'first', {action: 'close'}, true);
  assert.match((await call('one', 'second', open('/read'))).text, /fresh session/);
});

realBrowser('credential fields force private operator control until explicit approval of the resulting page', async t => {
  const launch = chromium.launch.bind(chromium);
  const address = 'https://signin.example';
  t.mock.method(chromium, 'launch', async options => {
    const process = await launch(options);
    const newContext = process.newContext.bind(process);
    t.mock.method(process, 'newContext', async settings => {
      const context = await newContext(settings);
      await context.route(address + '/**', route => route.fulfill({
        contentType: 'text/html',
        body: `<body>
            <input type="password" role="textbox" aria-label="Secret">
            <button onclick="document.body.innerHTML='<main>Approved</main>'">Continue</button>
            <select role="combobox"><option disabled>Disabled</option><option value="2">Second</option></select>
          </body>`,
      }));
      return context;
    });
    return process;
  });
  const browser = new InteractiveBrowser({urlGuard: { resolve: async () => [{ address: '1.1.1.1', family: 4 }] }});
  t.after(() => browser.close());
  const call = (action, operator = false) => browser.call('session', action, undefined, operator);
  assert.deepEqual(await call({action: 'open', url: address + '/?private'}), {state: 'takeover'});
  await assert.rejects(call({action: 'screenshot'}), {code: 'browser_takeover'});
  await assert.rejects(call({action: 'resume'}), {code: 'browser_operator_required'});
  const login = await call({action: 'read'}, true);
  assert.equal(login.url, address);
  assert.equal(login.elements[0].role, 'password');
  assert.equal(login.elements[2].role, 'select');
  assert.deepEqual(login.elements[2].options, [{label: 'Second', value: '2'}]);
  const filled = await call({action: 'fill', ref: login.elements[0].ref, value: 'synthetic-input'}, true);
  assert.doesNotMatch(JSON.stringify(filled), /synthetic-input/);
  assert.equal((await call({action: 'resume'}, true)).state, 'takeover');
  const done = await call({action: 'click', ref: filled.elements[1].ref}, true);
  assert.match(done.text, /Approved/);
  await assert.rejects(call({action: 'read'}), {code: 'browser_takeover'});
  await call({action: 'resume'}, true);
  assert.match((await call({action: 'read'})).text, /Approved/);
  await assert.rejects(call({action: 'screenshot'}), {code: 'browser_operator_required'});
  await assert.rejects(call({action: 'open', url: address}), {code: 'browser_operator_required'});
});
