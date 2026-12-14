'use strict';

// Local matching only. Never include the private question in a network
// request, a cache key or the text returned to the model.
function terms(text) {
  return text.normalize('NFKC').toLowerCase().match(/[\p{L}\p{N}]{3,}/gu) ?? [];
}

const generic = new Set(terms(
  'the what how which page pages number give tell source pdf manual document official link online ' +
  'cosa serve quale qual pagina pagine numero dammi dimmi con del della delle nel alla per usa ' +
  'una cerca solo senza manuale documento fonte ufficiale capitolo sezione chapter section',
));

/**
 * Index the bounded extraction by physical form feeds. An excerpt may help
 * even when it does not support a page citation. The optional page requires
 * a distinctive topic match and a clear winner outside the table of contents.
 */
function documentPassages(text, question = '') {
  if (typeof text !== 'string' || text.length > 48000 || typeof question !== 'string') {
    throw new RangeError('Expected bounded document text and a local question');
  }
  const wanted = new Set(terms(question.slice(0, 4096)).slice(0, 128)
    .filter(word => !generic.has(word) && /\p{L}/u.test(word)));
  const pages = text.split('\f', 513);
  if (pages.length > 512) throw new RangeError('Too many page breaks');
  const passages = [];
  const ranked = [];
  const frequency = new Map();
  for (const [index, page] of pages.entries()) {
    const counts = new Map();
    const lines = page.split('\n');
    const prose = lines.filter(line => !/(?:\.{3,}|…{2,})/.test(line));
    const contents = lines.length - prose.length >= 2 ||
      /^(?:table of contents|contents|index|indice|sommario)\s*$/im.test(page);
    for (const word of terms(prose.join(' '))) {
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
    if (parts.length) ranked.push({ index, counts, parts, contents });
  }
  for (const candidate of ranked) {
    let score = 0;
    let strongest = 0;
    for (const [word, count] of candidate.counts) {
      const weight = Math.log((ranked.length + 1) / frequency.get(word));
      const value = weight * Math.log1p(Math.min(count, 8));
      score += value;
      if (value > strongest) { strongest = value; candidate.anchor = word; }
    }
    candidate.score = candidate.contents ? 0 : score + strongest;
  }
  ranked.sort((a, b) => b.score - a.score);
  const first = ranked[0];
  if (!first) return { excerpt: '', passages };
  const { index, anchor, parts, counts } = first;
  const selected = anchor && parts.find(part => terms(part).includes(anchor));
  const excerpt = 'Page ' + (index + 1) + '\n' + (selected || parts[0]);
  const result = { excerpt, passages };
  if (ranked.length > 1 && selected && first.score > 1.15 * ranked[1].score &&
      ranked.slice(1).every(other => other.contents || counts.get(anchor) >= 2 * (other.counts.get(anchor) ?? 0))) {
    result.page = index + 1;
  }
  return result;
}

function pdfKey(value) {
  if (typeof value !== 'string' || value.length > 4096) return;
  try {
    const url = new URL(value);
    if (!/^https?:$/.test(url.protocol) || url.username || url.password || !/\.pdf$/i.test(url.pathname)) return;
    url.hash = '';
    // A literal comma and its percent-encoded spelling are common variants
    // in document citations. Never decode separators or change the query.
    url.pathname = url.pathname.replace(/%2c/gi, ',');
    return url.href;
  } catch {
    return;
  }
}

const pageRequest = /\b(?:pagina\b(?!\s+web)|pagine|pag\.|page numbers?|which page|what page|on page|cite (?:the )?page|include (?:the )?page|with (?:the )?page)\b/i;
const noPage = /\b(?:senza|non|no|without|do not|don't)\s+(?:\w+\s+){0,3}(?:pag(?:ina|ine)?|pages?)\b/i;
const existing = /\b(?:p{1,2}|pag|pagina|pagine|pages?)\.?\s*(?:n(?:umero|umber)?\.?\s*)?[:=#-]?\s*\d|#page=|\b\d+\s*(?:ª|a|th|st|nd|rd)\s+(?:pagina|page)\b/i;

/** Call only with the current turn's verified PDF readings, never model-supplied metadata. */
function annotatePdfPage(answer, question, evidence) {
  if (typeof answer !== 'string' || typeof question !== 'string' || !Array.isArray(evidence) ||
      !pageRequest.test(question) || noPage.test(question) || existing.test(answer)) return answer;
  if (/\b(?:pagina|pagine|pages?)\b/i.test(answer.replace(/https?:\/\/\S+/gi, ''))) return answer;
  const byUrl = new Map();
  for (const reading of evidence) {
    const key = pdfKey(reading?.url);
    if (!key) continue;
    const page = reading.page;
    if (!Number.isInteger(page) || page < 1 || page > 512 || (byUrl.has(key) && byUrl.get(key) !== page)) {
      byUrl.set(key, null);
    } else {
      byUrl.set(key, page);
    }
  }
  let citation;
  for (const match of answer.matchAll(/https?:\/\/[^\s<>"'\x60\[\]]+/gi)) {
    if (match.index && !/[\s(<\[]/.test(answer[match.index - 1])) continue;
    const raw = match[0].replace(/[.,;:!?)]+$/, '');
    const key = pdfKey(raw);
    const page = byUrl.get(key);
    if (!page) continue;
    if (citation && citation.key !== key) return answer;
    let end = match.index + raw.length;
    if (answer[end] === '>' && answer[match.index - 1] === '<') end++;
    if (answer[end] === ')' && answer.slice(0, match.index).endsWith('](')) end++;
    citation ??= { end, key, page };
  }
  if (!citation) return answer;
  const { end, page } = citation;
  return answer.slice(0, end) + ' (p. ' + page + ')' + answer.slice(end);
}

exports.documentPassages = documentPassages;
exports.annotatePdfPage = annotatePdfPage;
