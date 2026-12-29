import assert from 'node:assert/strict';
import test from 'node:test';
import { keyEvents, parseKey, parseKeys, parseModifiers } from './keys.js';
import { binary, browser } from './test-fixture.mjs';

test('key names map to complete events and unknown names send nothing', () => {
  assert.deepEqual(parseKey('Enter', 'linux'), { key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, text: '\r', modifiers: 0 });
  assert.deepEqual(parseKey('.', 'linux'), { key: '.', code: 'Period', windowsVirtualKeyCode: 190, text: '.', modifiers: 0 });
  assert.equal(parseKey('shift+a', 'linux').text, 'A');
  assert.equal(parseKey('ctrl+a', 'linux').text, undefined, 'a shortcut never types its letter');
  assert.equal(parseKey('ctrl++', 'linux').key, '+');
  assert.equal(parseKey('Page_Down', 'linux').key, 'PageDown');
  assert.deepEqual(parseKey('cmd+a', 'darwin').commands, ['selectAll']);
  assert.equal(parseKey('cmd+a', 'darwin').modifiers, 4);
  assert.equal(parseKey('cmd+a', 'linux').modifiers, 2, 'cmd is the platform shortcut key');
  assert.equal(parseModifiers('cmd+shift', 'darwin'), 12);
  assert.deepEqual(parseKeys(' ', 'linux').map((item) => item.code), ['Space']);
  assert.throws(() => parseKeys('Enter Bogus', 'linux'), /Unknown key "Bogus"/);
  const { press, release } = keyEvents(parseKey('ctrl+shift+k', 'linux'));
  assert.deepEqual(press.map((event) => event.code), ['ControlLeft', 'ShiftLeft', 'KeyK']);
  assert.deepEqual(release.map((event) => event.code), ['KeyK', 'ShiftLeft', 'ControlLeft']);
  assert.equal(release.at(-1).modifiers, 0);
});

test('computer key has the native effect of each named key', { skip: !binary }, async (t) => {
  const { ok, call, textOf, open, evaluate } = await browser(t);
  const tabId = await open();
  await evaluate(tabId, `document.body.innerHTML = '<form onsubmit="event.preventDefault();window.submitted=(window.submitted||0)+1"><input id="field" value="abc"></form>' +
    '<button id="next">Next</button><textarea id="area">one two</textarea><div style="height:4000px"></div>';
    window.pressed = []; addEventListener('keypress', (event) => pressed.push(event.keyCode), true);
    field.focus(); field.setSelectionRange(3, 3); 0`);
  const key = (text, more = {}) => ok('computer', { tabId, action: 'key', text, ...more });
  await key('Enter');
  assert.equal(await evaluate(tabId, 'window.submitted'), 1, 'Enter submits the form');
  assert.deepEqual(await evaluate(tabId, 'pressed'), [13]);
  await key('Backspace');
  assert.equal(await evaluate(tabId, 'field.value'), 'ab');
  await key('ArrowLeft Delete');
  assert.equal(await evaluate(tabId, 'field.value'), 'a');
  await key('.');
  assert.equal(await evaluate(tabId, 'field.value'), 'a.', 'a period is not the Delete key');
  await key("'");
  await key('shift+b');
  assert.equal(await evaluate(tabId, 'field.value'), "a.'B");
  await key('cmd+a Backspace');
  assert.equal(await evaluate(tabId, 'field.value'), '', 'the platform shortcut selects everything');
  await key('Tab');
  assert.equal(await evaluate(tabId, 'document.activeElement.id'), 'next');
  await key('Tab End Enter x', {});
  assert.equal(await evaluate(tabId, 'area.value'), 'one two\nx');
  await evaluate(tabId, 'area.blur(); 0');
  await key('PageDown', { repeat: 2 });
  assert.ok(await evaluate(tabId, 'new Promise((resolve) => setTimeout(() => resolve(scrollY), 600))') > 400, 'PageDown scrolls');
  const before = await evaluate(tabId, 'pressed.length');
  const unknown = await call('computer', { tabId, action: 'key', text: 'x Bogus' });
  assert.equal(unknown.isError, true);
  assert.match(textOf(unknown), /Unknown key "Bogus"/);
  assert.equal(await evaluate(tabId, 'pressed.length'), before, 'nothing was sent');
});
