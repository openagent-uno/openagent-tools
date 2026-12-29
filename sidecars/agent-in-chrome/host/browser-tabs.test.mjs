import assert from 'node:assert/strict';
import { readdir } from 'node:fs/promises';
import path from 'node:path';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { binary, browser, pages, pipeBrowser } from './test-fixture.mjs';

const as = (session) => ({ 'openagent/session': session });
const code = (result) => result.structuredContent?.error?.code;
const ref = (text, label) => text.split('\n').filter((line) => line.includes(label)).map((line) => line.match(/\[(\w+_\d+)\]/)?.[1]).find(Boolean);
const site = (t) => pages(t, {
  '/': '<title>Work</title><h1>Work</h1><input aria-label="Note"><button onclick="window.open(\'/popup\')">Open</button>', '/popup': '<title>Popup</title><h1>Popup</h1>',
  '/unsaved': '<title>Unsaved</title><textarea aria-label="Text"></textarea><script>addEventListener("beforeunload",event=>event.preventDefault())</script>',
});

test('tabs can be closed, unsaved input is protected and the browser keeps one tab', { skip: !binary, timeout: 60000 }, async (t) => {
  const { url } = await site(t);
  const page = await browser(t);
  const [initial] = await page.tabs();
  const first = await page.open(url()), second = await page.open(url('/unsaved'));
  assert.match(await page.ok('tabs_close_mcp', { tabId: first }), new RegExp(`Closed tab ${first}`));
  assert.equal(code(await page.call('tabs_close_mcp', { tabId: first })), 'tab_not_found');

  const field = ref(await page.ok('read_page', { tabId: second, filter: 'compact' }), 'Text');
  await page.ok('computer', { tabId: second, action: 'left_click', ref: field });
  await page.ok('computer', { tabId: second, action: 'type', text: 'draft' });
  const refused = await page.call('tabs_close_mcp', { tabId: second });
  assert.equal(code(refused), 'dialog_open');
  await page.ok('browser_dialog', { tabId: second, action: 'dismiss' });
  assert.equal((await page.tabs()).length, 2, 'the unsaved tab stays');
  await page.call('tabs_close_mcp', { tabId: second });
  assert.match(await page.ok('browser_dialog', { tabId: second, action: 'accept' }), /tab is closed/i);

  await page.ok('tabs_close_mcp', { tabId: initial.tabId });
  const left = await page.tabs();
  assert.equal(left.length, 1);
  assert.notEqual(left[0].tabId, initial.tabId);

  const third = await page.open(url());
  await page.open(url());
  await page.evaluate(third, 'setTimeout(()=>alert("blocked"),50);1');
  await delay(200);
  assert.match(await page.ok('tabs_close_mcp', { scope: 'session' }), /alert dialog was dismissed/);
  assert.deepEqual((await page.tabs()).map((tab) => tab.tabId), left.map((tab) => tab.tabId), 'only the tabs opened here are closed');
  assert.equal((await page.call('tabs_close_mcp', {})).isError, true);
});

test('an agent session cannot see, change, close or restart the tabs of another', { skip: !binary, timeout: 60000 }, async (t) => {
  const { url } = await site(t);
  const page = await browser(t, { environment: { OPENAGENT_BROWSER_SESSION_IDLE_MS: '2500' } });
  const [shared] = await page.tabs();
  const a = as('session-a'), b = as('session-b');
  const tabId = await page.open(url(), a);
  const own = await page.open(url(), b);

  const listed = JSON.parse(await page.ok('tabs_context_mcp', {}, b));
  assert.deepEqual(listed.availableTabs.map((tab) => tab.tabId).sort(), [shared.tabId, own].sort());
  assert.equal(listed.otherSessionTabs, 1);
  for (const [name, args] of [['navigate', { url: 'about:blank' }], ['computer', { action: 'screenshot' }], ['javascript_tool', { action: 'javascript_exec', text: '1' }], ['tabs_close_mcp', {}],
    ['resize_window', { width: 500, height: 400 }], ['browser_locate', { locator: { text: 'Work' } }], ['browser_dialog', { action: 'status' }]]) {
    assert.equal(code(await page.call(name, { tabId, ...args }, b)), 'tab_in_use', name);
  }
  for (const [name, args] of [['remove_extension', { id: 'a'.repeat(32) }], ['browser_control', { action: 'detach' }]]) assert.equal(code(await page.call(name, args, b)), 'browser_in_use', name);

  // A popup belongs to the session whose page opened it.
  const popup = Number((await page.ok('computer', { tabId, action: 'left_click', ref: ref(await page.ok('read_page', { tabId, filter: 'compact' }, a), '"Open"') }, a)).match(/Opened tab (\d+)/)[1]);
  assert.equal(code(await page.call('read_page', { tabId: popup }, b)), 'tab_in_use');
  await page.ok('read_page', { tabId: popup }, a);

  // A free tab goes to the first session that changes it; reading does not take it.
  await page.ok('read_page', { tabId: shared.tabId }, a);
  await page.ok('navigate', { tabId: shared.tabId, url: url() }, b);
  assert.equal(code(await page.call('navigate', { tabId: shared.tabId, url: url() }, a)), 'tab_in_use');
  const shot = (await page.ok('computer', { tabId: own, action: 'screenshot' }, b)).match(/screenshot_[\w-]+/)[0];
  assert.match(page.textOf(await page.call('upload_image', { tabId, imageId: shot, ref: 'abc_1' }, a)), /not found/);

  // The host itself is not restricted, and idle sessions let go.
  await page.ok('read_page', { tabId });
  assert.match(await page.ok('tabs_close_mcp', { scope: 'session' }, b), new RegExp(String(own)));
  assert.ok((await page.tabs(a)).some((tab) => tab.tabId === tabId));
  await delay(2700);
  await page.ok('navigate', { tabId, url: url('/popup') }, b);
  assert.equal(code(await page.call('read_page', { tabId }, a)), 'tab_in_use');
});

test('parallel actions on one tab do not interleave', { skip: !binary, timeout: 60000 }, async (t) => {
  const { url } = await site(t);
  const page = await browser(t);
  const tabId = await page.open(url());
  await page.ok('computer', { tabId, action: 'left_click', ref: ref(await page.ok('read_page', { tabId, filter: 'compact' }), 'Note') });
  await Promise.all(['a b c', 'd e f', 'g h i'].map((text) => page.ok('computer', { tabId, action: 'key', text })));
  assert.match(await page.evaluate(tabId, 'document.querySelector("input").value'), /^(abc|def|ghi){3}$/);
});

test('upload_image takes a plain file name and keeps the file until the tab closes', { skip: !binary, timeout: 60000 }, async (t) => {
  const { url } = await pages(t, { '/': `<title>Upload</title><input type="file" aria-label="Picture"><p>none</p><button onclick="document.querySelector('input').files[0].arrayBuffer().then(b=>document.querySelector('p').textContent='read '+b.byteLength,e=>document.querySelector('p').textContent='failed '+e.name)">Send</button>` });
  const page = await pipeBrowser(t);
  const tabId = await page.open(url());
  const imageId = (await page.ok('computer', { tabId, action: 'screenshot' })).match(/screenshot_[\w-]+/)[0];
  const view = await page.ok('read_page', { tabId, filter: 'compact' });
  for (const filename of ['../../escape.jpg', '/tmp/escape.jpg', 'a\\b.jpg', '..', '']) {
    assert.equal((await page.call('upload_image', { tabId, imageId, ref: ref(view, 'Picture'), filename })).isError, true, filename);
  }
  const uploaded = await page.ok('upload_image', { tabId, imageId, ref: ref(view, 'Picture'), filename: 'chart 1.jpg' });
  assert.match(uploaded, /files="chart 1\.jpg"/);
  await delay(6000); // the old fixed deletion delay
  assert.match(await page.ok('computer', { tabId, action: 'left_click', ref: ref(view, 'Send') }), /read \d{3,}/);
  const kept = async () => (await readdir(path.join(page.directory, 'profile'))).filter((name) => name.startsWith('openagent-upload-'));
  assert.equal((await kept()).length, 1);
  await page.ok('tabs_close_mcp', { tabId });
  assert.deepEqual(await kept(), []);
});
