import assert from 'node:assert/strict';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { binary, browser, pages, pipeBrowser } from './test-fixture.mjs';

const json = async (page, name, args) => {
  const result = await page.call(name, args);
  if (result.isError) throw new Error(`${name} failed: ${page.textOf(result)}`);
  const { observation, ...receipt } = result.structuredContent;
  // The first block stays JSON and the page text is readable on its own.
  assert.deepEqual(JSON.parse(result.content[0].text), receipt);
  assert.equal(result.content[1]?.text, observation);
  return result.structuredContent;
};

test('compact page refs and browser_locate handles stay separate in the same tab', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': '<label>Colour <input></label>' });
  const page = await browser(t);
  const tabId = await page.open();
  const view = await page.ok('navigate', { tabId, url: site.url(), observe: 'compact' });
  const ref = view.match(/textbox "Colour".*?\[(\w+_\d+)\]/)?.[1];
  assert.ok(ref);
  const failed = await page.call('browser_action', { tabId, action: 'fill', element_ref: ref, value: 'blue' });
  assert.equal(failed.structuredContent.error.code, 'wrong_element_target');
  assert.match(page.textOf(failed), /browser_locate/);
  assert.match(page.textOf(failed), /form_input/);
  const value = () => page.evaluate(tabId, 'document.querySelector("input").value');
  assert.equal(await value(), '');
  await page.ok('form_input', { tabId, ref, value: 'blue' });
  assert.equal(await value(), 'blue');
  const found = await json(page, 'browser_locate', { tabId, locator: { label: 'Colour' } });
  await json(page, 'browser_action', { tabId, action: 'fill', element_ref: found.matches[0].element_ref, value: 'green' });
  assert.equal(await value(), 'green');
});

test('semantic tools work when the browser is reached through pipes', { skip: !binary || process.platform === 'win32', timeout: 90000 }, async (t) => {
  let site;
  site = await pages(t, {
    '/': (request, response) => { response.setHeader('content-type', 'text/html'); response.end(`<title>Pipe</title><label>Name <input></label><button onclick="document.querySelector('p').textContent='Hello '+document.querySelector('input').value">Greet</button><p>-</p>
      <input type="file" aria-label="Attachment" onchange="document.querySelector('p').textContent='File '+this.files[0].name+' '+this.files[0].size"><a href="/file" download>Export</a><iframe src="${site.other('/inner')}"></iframe>`); },
    '/inner': '<button onclick="this.textContent=\'Inner pressed\'">Inner</button>',
    '/file': (request, response) => { response.writeHead(200, { 'content-disposition': 'attachment; filename="report.csv"' }); response.end('a,b,c'); },
  });
  const page = await pipeBrowser(t);
  const tabId = await page.open(site.url());
  const { browsers: [support] } = await json(page, 'browser_capabilities', {});
  for (const key of ['semantic_locators', 'bounded_waits', 'cross_origin_frames', 'file_upload_payloads', 'downloads', 'file_chooser']) assert.equal(support[key], true, key);
  assert.deepEqual(support.unsupported_semantic_transports, []);

  await json(page, 'browser_action', { tabId, locator: { label: 'Name' }, action: 'fill', value: 'Ada' });
  const greeted = await json(page, 'browser_action', { tabId, locator: { role: 'button', name: 'Greet' }, action: 'click' });
  assert.match(greeted.observation, /Hello Ada/, 'the action reports what it changed');
  assert.equal(greeted.requires_fresh_observation, false);
  const { frames } = await json(page, 'browser_frames', { tabId });
  const inner = frames.find((frame) => frame.url.endsWith('/inner'));
  assert.match((await json(page, 'browser_action', { tabId, frame_ref: inner.frame_ref, locator: { text: 'Inner' }, action: 'click' })).observation, /Inner pressed/);
  assert.match((await json(page, 'browser_upload', { tabId, locator: { label: 'Attachment' }, files: [{ name: 'note.txt', data_base64: Buffer.from('hello').toString('base64') }] })).observation, /File note\.txt 5/);

  assert.match((await json(page, 'browser_action', { tabId, locator: { text: 'Export' }, action: 'click' })).observation, /Download started: "report\.csv"/);
  let download;
  for (let i = 0; i < 50 && download?.state !== 'completed'; i++) { await delay(50); [download] = (await json(page, 'browser_downloads', { tabId, action: 'list' })).downloads; }
  assert.equal(download?.state, 'completed');
  const { data_base64 } = await json(page, 'browser_downloads', { tabId, action: 'read', download_id: download.download_id });
  assert.equal(Buffer.from(data_base64, 'base64').toString(), 'a,b,c');
  // Semantic and basic tools share the page.
  assert.match(await page.ok('read_page', { tabId, filter: 'compact' }), /File note\.txt 5/);
});

test('a cancelled or expired operation leaves the connection and every handle in place', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': '<title>Keep</title><button onclick="this.textContent=\'Clicked \'+(window.count=(window.count||0)+1)">Go</button><button id=late style="display:none" onclick="window.lateClicked=true">Late</button>' });
  const page = await browser(t);
  const [first, second] = [await page.open(site.url()), await page.open(site.url())];
  const element = async (tabId) => (await json(page, 'browser_locate', { tabId, locator: { role: 'button', name: 'Go' } }));
  const a = await element(first), b = await element(second);
  const abort = new AbortController();
  const waiting = page.call('browser_locate', { tabId: first, locator: { css: '#late' }, wait_for: 'visible', timeout_ms: 20000 }, undefined, { signal: abort.signal });
  await delay(300);
  abort.abort();
  await assert.rejects(waiting);
  const expired = await page.call('browser_action', { tabId: first, locator: { css: '#late' }, action: 'click', timeout_ms: 300 });
  assert.equal(expired.isError, true);
  await page.evaluate(first, 'document.querySelector("#late").style.display="";1');
  await delay(300);
  assert.equal(await page.evaluate(first, 'window.lateClicked'), undefined, 'the abandoned action does not fire later');

  for (const [tabId, found] of [[first, a], [second, b]]) {
    const clicked = await json(page, 'browser_action', { tabId, frame_ref: found.frame_ref, document_id: found.document_id, element_ref: found.matches[0].element_ref, action: 'click' });
    assert.match(clicked.observation, /Clicked 1/);
  }
  assert.ok(a.matches[0].element_ref.length <= 12 && a.frame_ref.length <= 12);
});

test('semantic actions report dialogs and never answer them', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': '<title>Ask</title><button onclick="document.querySelector(\'p\').textContent=\'answer \'+confirm(\'Continue?\')">Ask</button><p>-</p>' });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const asked = await json(page, 'browser_action', { tabId, locator: { role: 'button', name: 'Ask' }, action: 'click' });
  assert.deepEqual(asked.dialog, { type: 'confirm', message: 'Continue?' });
  assert.match(asked.observation, /browser_dialog/);
  const refused = await page.call('browser_locate', { tabId, locator: { text: 'Ask' } });
  assert.equal(refused.structuredContent.error.code, 'dialog_open');
  // Attaching the semantic layer afterwards must not answer it either.
  assert.match(await page.ok('browser_dialog', { tabId, action: 'accept' }), /answer true/);
});

test('attaching the semantic tools while a dialog is open neither answers it nor blocks other tabs', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': '<title>Ask</title><button onclick="document.querySelector(\'p\').textContent=\'answer \'+confirm(\'Continue?\')">Ask</button><p>-</p>', '/other': '<title>Other</title><button onclick="this.textContent=\'Worked\'">Other</button>' });
  const page = await browser(t);
  const asking = await page.open(site.url()), other = await page.open(site.url('/other'));
  const { matches } = { matches: (await page.ok('find', { tabId: asking, query: 'Ask' })).match(/\[(\w+)\] button/) };
  assert.match(await page.ok('computer', { tabId: asking, action: 'left_click', ref: matches[1] }), /Dialog open/);
  const started = Date.now();
  const worked = await json(page, 'browser_action', { tabId: other, locator: { role: 'button', name: 'Other' }, action: 'click' });
  assert.match(worked.observation, /Worked/);
  assert.ok(Date.now() - started < 8000, `took ${Date.now() - started} ms`);
  assert.match(await page.ok('browser_dialog', { tabId: asking, action: 'accept' }), /answer true/);
  assert.match((await json(page, 'browser_locate', { tabId: asking, locator: { text: 'answer true' } })).matches[0].text, /answer true/);
});
