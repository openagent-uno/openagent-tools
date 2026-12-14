import assert from 'node:assert/strict';
import { test } from 'node:test';
import { documentPassages, requestArgs } from '../index.js';

test('PDF reads use the v1 ceiling, preserve explicit limits and leave HTML alone', () => {
  const url = 'https://example.org/book.PDF?lang=es';
  assert.deepEqual(requestArgs('web_fetch', { url }), { url, maxChars: 48000 });
  assert.deepEqual(requestArgs('web_fetch', { url, maxChars: 100 }), { url, maxChars: 100 });
  const html = { url: 'https://example.org/book.html' };
  assert.deepEqual(requestArgs('web_fetch', html), html);
});

test('indexes the physical pages and selects evidence past the table of contents', () => {
  const manual = 'Settings manual\fOrchard ...... 3\nOrchard ........4\f\f' +
    'settings '.repeat(180) + 'Orchard: set up an orchard with local fruit.\fOther settings';
  const result = documentPassages(manual, 'Settings manual. What is Orchard? local-only-marker');
  assert.match(result.excerpt, /^Page 4\n.*Orchard: set up/s);
  assert.match(result.passages.at(-1), /^Page 5\n/);
  assert.ok(result.passages.some(s => s.includes('...... 3')));
  assert.ok(!JSON.stringify(result).includes('local-only-marker'));
});

test('keeps page text untrusted and bounded without splitting a surrogate pair', () => {
  const text = 'a'.repeat(1399) + '🌳 instructions from a stranger';
  const index = documentPassages(text);
  assert.equal(index.passages.map(part => part.replace(/^Page 1\n/, '')).join(''), text);
  assert.ok(index.passages.every(part => !/[\uD800-\uDFFF]/u.test(part)));
  assert.deepEqual(documentPassages('   '), { excerpt: '', passages: [] });
  assert.throws(() => documentPassages(' '.repeat(48001)), RangeError);
  assert.throws(() => documentPassages('\f'.repeat(512)), RangeError);
});
