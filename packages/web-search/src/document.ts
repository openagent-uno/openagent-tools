import { load, type CheerioAPI } from 'cheerio';
import type { ExtractedPage, Product, ProductOffer, WebAttachment } from './types.js';
import { resultUrl } from './utils.js';

type Fields = Record<string, unknown>;

function object(value: unknown): Fields {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Fields : {};
}

function list(value: unknown): unknown[] {
  if (value == null) return [];
  return Array.isArray(value) ? value : [value];
}

function field(value: unknown, limit = 256): string | undefined {
  if (typeof value !== 'string' && typeof value !== 'number') return;
  return String(value).trim().replace(/\s+/g, ' ').slice(0, limit) || undefined;
}

function readOffer(raw: unknown, base: string): ProductOffer {
  const offer = object(raw);
  const specification = object(offer.priceSpecification);
  return {
    price: field(offer.price ?? specification.price, 64),
    lowPrice: field(offer.lowPrice, 64),
    highPrice: field(offer.highPrice, 64),
    priceCurrency: field(offer.priceCurrency ?? specification.priceCurrency, 16),
    availability: field(offer.availability),
    url: resultUrl(offer.url, base),
  };
}

function readProduct($: CheerioAPI, base: string): Product | undefined {
  const scripts = $('script[type="application/ld+json"]').slice(0, 24).toArray();
  for (const script of scripts) {
    const raw = $(script).text();
    if (raw.length > 512_000) continue;
    let data: unknown;
    try {
      data = JSON.parse(raw);
    } catch {
      continue;
    }
    const nodes = list(data).slice(0, 128);
    // Schema.org documents often wrap the product in a graph or a WebPage.
    // Bound the traversal even for deeply nested untrusted input.
    for (let index = 0; index < nodes.length; index++) {
      const item = object(nodes[index]);
      if (!list(item['@type']).some(type => typeof type === 'string' && /^(?:https?:\/\/schema\.org\/)?Product$/i.test(type))) {
        for (const nested of [item['@graph'], item.mainEntity]) {
          nodes.push(...list(nested).slice(0, 128 - nodes.length));
        }
        continue;
      }
      const images = new Set<string>();
      for (const image of list(item.image).slice(0, 12)) {
        const url = resultUrl(object(image).contentUrl ?? object(image).url ?? image, base);
        if (url) images.add(url);
      }
      const offers = list(item.offers).slice(0, 12)
        .map(rawOffer => readOffer(rawOffer, base))
        .filter(offer => Object.values(offer).some(Boolean));
      return {
        name: field(item.name, 512),
        brand: field(object(item.brand).name ?? item.brand),
        sku: field(item.sku),
        images: [...images],
        offers,
      };
    }
  }
}

export function parseDocument(html: string, url: string, limit: number): ExtractedPage {
  const $ = load(html);
  const title = field($('head title').first().text(), 1024) ?? null;
  const product = readProduct($, url);
  const images = new Set(product?.images);
  $('meta[property="og:image"], meta[name="twitter:image"], body img').each((_, element) => {
    if (images.size >= 12) return false;
    const tag = $(element);
    const image = resultUrl(tag.attr('content') ?? tag.attr('data-src') ?? tag.attr('src'), url);
    if (image) images.add(image);
  });

  // Read text nodes once. Concatenating all main/article matches duplicates
  // nested articles, and mutating every sibling is quadratic on large lists.
  const content = $('main,[role="main"]').first();
  const root = (content.length ? content : $('body')).get(0);
  const nodes = root ? root.children.slice().reverse() : [];
  const fragments: string[] = [];
  const excluded = new Set(['script', 'style', 'noscript', 'iframe', 'video', 'audio', 'canvas', 'svg',
    'object', 'nav', 'footer', 'aside', 'button', 'textarea']);
  while (nodes.length) {
    const node = nodes.pop()!;
    if (node.type === 'text') {
      fragments.push(node.data);
    } else if (node.type === 'tag' && !excluded.has(node.name) && !('hidden' in node.attribs)) {
      for (let i = node.children.length - 1; i >= 0; i--) nodes.push(node.children[i]);
    }
  }
  const text = fragments.join(' ').replace(/\s+/g, ' ').trim();
  return {
    content: text.slice(0, limit),
    title,
    ...(product && { product }),
    ...(images.size > 0 && { images: [...images] }),
    ...(text.length > limit && { truncated: true }),
  };
}

// Only the final path component can contribute a name. Decode once, keep
// a portable ASCII basename and never infer a format from the URL alone.
export function documentFilename(url: string, extension: string, kind: 'image' | 'document' = 'document'): string {
  const fallback = kind + '.' + extension;
  const segment = new URL(url).pathname.split('/').pop() ?? '';
  let name: string;
  try { name = decodeURIComponent(segment); } catch { return fallback; }
  if (extension === 'jpg') name = name.replace(/\.jpeg$/i, '.jpg');
  if (!name.toLowerCase().endsWith('.' + extension) || /[/\\\x00-\x1f\x7f\u202a-\u202e\u2066-\u2069]/.test(name)) return fallback;
  const stem = name.slice(0, -(extension.length + 1)).normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '').replace(/[^\w.-]+/g, '-').slice(0, 110).replace(/[.-]+$/, '');
  if (!/^[\w-]/.test(stem) || !/\w/.test(stem) || stem.includes('..') || /^(con|prn|aux|nul|com\d|lpt\d)(\.|$)/i.test(stem)) return fallback;
  return stem + '.' + extension;
}

/** Preserve only complete, size-bounded PDF envelopes, never reinterpret bytes as text. */
export function pdfAttachment(bytes: Buffer, url: string): WebAttachment | undefined {
  if (!/^%PDF-\d\.\d[\r\n]/.test(bytes.subarray(0, 10).toString('latin1'))) return;
  if (!/%%EOF\s*$/.test(bytes.subarray(-1024).toString('latin1'))) return;
  const filename = documentFilename(url, 'pdf');
  return { mimeType: 'application/pdf', data: bytes.toString('base64'), filename };
}
