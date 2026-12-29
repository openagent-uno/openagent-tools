import assert from 'node:assert/strict';
import test from 'node:test';
import { binary, browser, pages } from './test-fixture.mjs';

const ref = (text, label) => text.split('\n').find((line) => line.includes(label))?.match(/\[(\w+_\d+)\]/)?.[1];

test('dialogs are reported by the action that opened them and wait for an explicit answer', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/': `<title>Dialogs</title><button onclick="document.querySelector('p').textContent='deleted '+confirm('Delete the draft?')">Delete</button>
      <button onclick="document.querySelector('p').textContent='name '+prompt('New name','old')">Rename</button>
      <button onclick="alert('Saved');document.querySelector('p').textContent='closed'">Save</button><p>idle</p><input aria-label="Note">`,
    '/leave': `<title>Unsaved</title><textarea aria-label="Text"></textarea><script>addEventListener('beforeunload',event=>event.preventDefault())</script>`,
    '/next': '<title>Next</title><h1>Next page</h1>',
  });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const view = await page.ok('read_page', { tabId, filter: 'compact' });
  const click = (label) => page.call('computer', { tabId, action: 'left_click', ref: ref(view, label) });

  await t.test('confirm: reported once, blocks nothing else, dismissed and accepted on request', async () => {
    const opened = await click('Delete');
    assert.ok(!opened.isError);
    assert.match(page.textOf(opened), /Dialog open: confirm "Delete the draft\?"/);
    assert.deepEqual(opened.structuredContent.dialog, { type: 'confirm', message: 'Delete the draft?' });

    // Every other call explains the situation at once instead of timing out.
    for (const [name, args] of [['read_page', { filter: 'compact' }], ['computer', { action: 'left_click', coordinate: [10, 10] }], ['javascript_tool', { action: 'javascript_exec', text: '1' }]]) {
      const started = Date.now();
      const refused = await page.call(name, { tabId, ...args });
      assert.equal(refused.isError, true, name);
      assert.equal(refused.structuredContent.error.code, 'dialog_open', name);
      assert.ok(Date.now() - started < 1500, `${name} took ${Date.now() - started} ms`);
    }
    assert.match(await page.ok('browser_dialog', { tabId, action: 'status' }), /confirm "Delete the draft\?"/);

    const dismissed = await page.ok('browser_dialog', { tabId, action: 'dismiss' });
    assert.match(dismissed, /confirm dismissed/);
    assert.match(dismissed, /deleted false/, 'the answer reports what the suspended action changed');

    await click('Delete');
    assert.match(await page.ok('browser_dialog', { tabId, action: 'accept' }), /deleted true/);
    assert.match(await page.ok('browser_dialog', { tabId, action: 'status' }), /No dialog/);
    assert.equal((await page.call('browser_dialog', { tabId, action: 'accept' })).structuredContent.error.code, 'no_dialog');
  });

  await t.test('prompt: needs text, and alert only needs to be closed', async () => {
    const opened = await click('Rename');
    assert.deepEqual(opened.structuredContent.dialog, { type: 'prompt', message: 'New name', default_text: 'old' });
    assert.equal((await page.call('browser_dialog', { tabId, action: 'accept' })).structuredContent.error.code, 'text_required');
    assert.match(await page.ok('browser_dialog', { tabId, action: 'accept', text: 'new' }), /name new/);
    assert.match(page.textOf(await click('Save')), /Dialog open: alert "Saved"/);
    assert.match(await page.ok('browser_dialog', { tabId, action: 'accept' }), /closed/);
  });

  await t.test('a dialog opened by a script or a timer is reported too', async () => {
    const script = await page.call('javascript_tool', { tabId, action: 'javascript_exec', text: 'confirm("From script")' });
    assert.match(page.textOf(script), /paused[\s\S]*From script/);
    await page.ok('browser_dialog', { tabId, action: 'dismiss' });
    await page.evaluate(tabId, 'setTimeout(()=>alert("Session ends"),50);1');
    assert.match(page.textOf(await page.call('computer', { tabId, action: 'wait', duration: 0.3 })), /alert "Session ends"/);
    await page.ok('browser_dialog', { tabId, action: 'accept' });
  });

  await t.test('leaving a page with unsaved input asks, and both answers are respected', async () => {
    const leaving = await page.open(site.url('/leave'));
    const text = ref(await page.ok('read_page', { tabId: leaving, filter: 'compact' }), 'Text');
    await page.ok('computer', { tabId: leaving, action: 'left_click', ref: text });
    await page.ok('computer', { tabId: leaving, action: 'type', text: 'draft' });
    assert.match(page.textOf(await page.call('navigate', { tabId: leaving, url: site.url('/next') })), /Dialog open: beforeunload/);
    await page.ok('browser_dialog', { tabId: leaving, action: 'dismiss' });
    assert.equal(await page.evaluate(leaving, 'document.title'), 'Unsaved');
    assert.match(page.textOf(await page.call('navigate', { tabId: leaving, url: site.url('/next') })), /Dialog open: beforeunload/);
    assert.match(await page.ok('browser_dialog', { tabId: leaving, action: 'accept' }), /Next page/);
  });
});
