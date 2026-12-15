import { documentFilename } from './document.js';
import { EnhancedContentExtractor } from './enhanced-content-extractor.js';
import { SearchEngine } from './search-engine.js';
import type { Product, WebAttachment } from './types.js';
import type { UrlGuardOptions } from './url-guard.js';
import { deadline } from './web-limits.js';

export interface WebQuery {
  query: string;
  limit?: number;
  country?: string;
  language?: string;
  kind?: 'web' | 'images';
}

export interface WebHit {
  title: string;
  url: string;
  snippet: string;
  source?: string;
  thumbnail?: string;
}

export interface WebRead {
  url: string;
  maxChars?: number;
  render?: boolean;
}

export interface WebPage {
  url: string;
  title: string | null;
  text: string;
  truncated?: boolean;
  product?: Product;
  images?: string[];
  attachment?: WebAttachment;
}

/** Host-owned search and public reading. No interactive browser or saved profile is used. */
export class WebTools {
  private readonly engine = new SearchEngine();
  private readonly extractor: EnhancedContentExtractor;
  private readonly shutdown = new AbortController();

  constructor(guard: UrlGuardOptions = {}) {
    this.extractor = new EnhancedContentExtractor(guard);
  }

  private signal(caller?: AbortSignal) {
    const signal = this.shutdown.signal;
    return caller ? AbortSignal.any([caller, signal]) : signal;
  }

  async search(args: WebQuery, signal?: AbortSignal): Promise<{ results: WebHit[] }> {
    const response = await this.engine.search({
      query: args.query, kind: args.kind, numResults: args.limit,
      country: args.country, language: args.language, signal: this.signal(signal),
    });
    return {
      results: response.results.map(({ title, url, description, source, thumbnail }) => ({
        title, url, snippet: description,
        ...(source && { source }),
        ...(thumbnail && { thumbnail }),
      })),
    };
  }

  async read(args: WebRead, signal?: AbortSignal): Promise<WebPage> {
    if (!args.url || args.url.length > 4096) throw new RangeError('Invalid URL');
    if (args.maxChars !== undefined && (!Number.isSafeInteger(args.maxChars) || args.maxChars < 1)) {
      throw new RangeError('Invalid character limit');
    }
    const page = await this.extractor.extractPage({
      url: args.url, maxContentLength: args.maxChars ?? 12000,
      render: args.render, signal: deadline(this.signal(signal)), includePdf: true, includeOffice: true, includeMedia: true,
    });
    const result: WebPage = { url: page.finalUrl ?? args.url, title: page.title, text: page.content };
    if (page.truncated) result.truncated = true;
    if (page.product) result.product = page.product;
    if (page.images) result.images = page.images;
    if (page.image) {
      const { mimeType, data } = page.image;
      const ext = mimeType === 'image/jpeg' ? 'jpg' : mimeType.slice('image/'.length);
      result.attachment = { mimeType, data, filename: documentFilename(result.url, ext, 'image') };
    }
    if (page.pdf) result.attachment = page.pdf;
    if (page.office) result.attachment = page.office;
    if (page.media) result.attachment = page.media;
    return result;
  }

  async close(): Promise<void> {
    this.shutdown.abort();
    await Promise.all([this.engine.closeAll(), this.extractor.closeAll()]);
  }
}
