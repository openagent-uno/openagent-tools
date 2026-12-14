'use strict';

// Match terms locally. Never include a private question in a network request,
// a cache key, or the text returned to the model.
function terms(text) {
  return text.normalize('NFKC').toLowerCase().match(/[\p{L}\p{N}]{3,}/gu) ?? [];
}

/**
 * Provide a short reading window and a searchable index of the same bounded
 * Web v1 extraction. Only a PDF form feed identifies a physical page boundary.
 * All returned strings inherit the source's untrusted status.
 */
function documentPassages(text, question = '') {
  if (typeof text !== 'string' || text.length > 48000 || typeof question !== 'string') {
    throw new RangeError('Expected bounded document text and a local question');
  }
  const wanted = new Set(terms(question.slice(0, 4096)).slice(0, 128));
  const pages = text.split('\f', 513);
  if (pages.length > 512) throw new RangeError('Too many page breaks');
  const passages = [];
  const ranked = [];
  const frequency = new Map();
  for (const [index, page] of pages.entries()) {
    const counts = new Map();
    // Dot leaders often repeat every heading in a table of contents.
    for (const word of terms(page.split('\n').filter(line => !line.includes('....')).join(' '))) {
      if (wanted.has(word)) counts.set(word, (counts.get(word) ?? 0) + 1);
    }
    for (const word of counts.keys()) frequency.set(word, (frequency.get(word) ?? 0) + 1);
    const parts = [];
    const chars = Array.from(page.trim());
    for (let i = 0; i < chars.length; i += 1400) {
      const part = chars.slice(i, i + 1400).join('');
      parts.push(part);
      passages.push('Page ' + (index + 1) + '\n' + part);
    }
    if (parts.length) ranked.push({ index, counts, parts });
  }
  const weights = new Map();
  for (const [word, count] of frequency) {
    weights.set(word, Math.log((ranked.length + 1) / count));
  }
  let best = -1;
  let excerpt = '';
  for (const { index, counts, parts } of ranked) {
    let score = 0;
    let strongest = 0;
    let anchor;
    for (const [word, count] of counts) {
      const value = weights.get(word) * Math.log1p(Math.min(count, 8));
      score += value;
      if (value > strongest) { strongest = value; anchor = word; }
    }
    score += strongest;
    if (score <= best) continue;
    best = score;
    // Prefer the first occurrence of the most distinctive repeated term.
    const selected = anchor && parts.find(part => terms(part).includes(anchor));
    excerpt = 'Page ' + (index + 1) + '\n' + (selected || parts[0]);
  }
  return { excerpt, passages };
}

exports.documentPassages = documentPassages;
