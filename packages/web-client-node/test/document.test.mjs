import assert from 'node:assert/strict';
import { test } from 'node:test';
import { annotatePdfPage, documentPassages, requestArgs } from '../index.js';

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

test('page evidence requires physical breaks and a clear topic match beyond an index', () => {
  const title = 'Reader handbook';
  const toc = 'Contents\nOrchard ........ 17\nOrchard ........ 18';
  const prose = '5.7.1 Orchard care. This orchard needs regular pruning.';
  const q = 'Give the page number for Orchard';
  const evidence = documentPassages([title, toc, '', prose, 'Further notes'].join('\f'), q);
  assert.equal(evidence.page, 4);
  assert.match(evidence.excerpt, /^Page 4\n5\.7\.1/);
  for (const text of [prose, title + '\f' + toc, 'no\fmatching topic', prose + '\f' + prose, ' \f']) {
    assert.equal(documentPassages(text, q).page, undefined);
  }
  assert.equal(documentPassages('Title\f5.7.1 Controls', 'Which page is 5.7.1?').page, undefined);
});

test('annotations attach to the exact requested PDF citation while preserving the response', () => {
  const url = 'https://manual.example/notes%2Cedition.pdf?lang=it';
  const shown = url.replace('%2C', ',');
  const source = '[Guida](' + shown + ')';
  const answer = 'Vedi la sezione 5.7.1. ' + source + '.';
  const q = 'Dimmi anche il numero di pagina.';
  const evidence = [{ url, page: 10 }];
  assert.equal(annotatePdfPage(answer, q, evidence), 'Vedi la sezione 5.7.1. ' + source + ' (p. 10).');
  assert.equal(annotatePdfPage(shown, 'Which page?', evidence), shown + ' (p. 10)');
  for (const other of [
    'P. 7 in ' + source, 'Pagina 9. ' + source, 'page 11 ' + source, shown + '#page=14',
    shown + '&other=true', shown.replace('manual.', 'mirror.'), 'https://example.org/?url=' + shown,
    'No citation', 'Non ho verificato la pagina. ' + source,
  ]) assert.equal(annotatePdfPage(other, q, evidence), other);
  for (const question of ['Come funziona?', 'Senza numero di pagina', 'Summarize this web page.']) {
    assert.equal(annotatePdfPage(answer, question, evidence), answer);
  }
  for (const readings of [[], [{ url }], [{ url, page: -1 }], [...evidence, { url: shown, page: 9 }]]) {
    assert.equal(annotatePdfPage(answer, q, readings), answer);
  }
  const more = 'https://manual.example/more.pdf';
  assert.equal(annotatePdfPage(more + ' ' + answer, q, [...evidence, { url: more, page: 1 }]), more + ' ' + answer);
});
