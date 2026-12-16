import { domainToASCII } from 'node:url';
import { setTimeout as sleep } from 'node:timers/promises';
import { isAxiosError } from 'axios';
import { load } from 'cheerio';
import { BrowserPool } from './browser-pool.js';
import { brave, duckduckgo, hits, searxng, tavily, type Query } from './http-search.js';
import { withPage } from './render.js';
import type { SearchOptions, SearchResult, SearchResultWithMetadata } from './types.js';
import { resultUrl } from './utils.js';
import { upstreamFailure, type UpstreamFailure } from './upstream-failure.js';
import { deadline, Slots, webLimit } from './web-limits.js';

export { resolveChromiumExecutable } from './browser-executable.js';

// Search redirects are not sources. Decode known destination envelopes
// locally, then apply the same public URL filter as for direct results.
function bingDestination(value?: string): string | undefined {
  const candidate = resultUrl(value);
  if (!candidate) return;
  const url = new URL(candidate);
  if (!/^(?:www\.)?bing\.com$/.test(url.hostname) || url.pathname !== '/ck/a') return candidate;
  const wrapped = url.searchParams.get('u');
  if (!wrapped || !/^a1[A-Za-z0-9_-]+={0,2}$/.test(wrapped)) return;
  return resultUrl(Buffer.from(wrapped.slice(2), 'base64url').toString('utf8'));
}

// A provider may interpret a site operator as ordinary words. Only a single,
// positive hostname has a portable meaning. Leave compound syntax to the provider.
function explicitSite(query: string): string | undefined {
  if (query.match(/\bsite\s*:/gi)?.length !== 1) return;
  const outsideQuotes = query.replace(/"[^"]*"|“[^”]*”|«[^»]*»|(?:^|\s)'[^']*'(?=\s|$)/g, ' ');
  if (/[|()"“”«»]|(?:^|\s)(?:[-−]|(?:or|not|xor)\b)/i.test(outsideQuotes)) return;
  const value = /(?:^|\s)site:([\p{L}\p{M}\p{N}.-]+)\/?(?=\s|$)/iu.exec(outsideQuotes)?.[1];
  if (!value) return;
  const host = domainToASCII(value).replace(/\.$/, '');
  const labels = host.split('.');
  if (host.length > 253 || labels.length < 2 || !/[a-z]/.test(labels[labels.length - 1]) ||
      labels.some(label => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return;
  return host;
}

function withinSite(result: SearchResult, site: string): boolean {
  const destination = resultUrl(result.url);
  if (!destination) return false;
  const host = new URL(destination).hostname.replace(/\.$/, '');
  return host === site || host.endsWith('.' + site);
}

export class SearchUnavailableError extends Error {
  readonly code = 'search_unavailable';
  constructor(readonly failures: readonly UpstreamFailure[] = []) {
    super('No configured web search provider could complete this request');
  }
}

type Provider = (query: Query) => Promise<SearchResult[]>;

export class SearchEngine {
  private readonly browserPool = new BrowserPool();
  private readonly slots = new Slots(5);

  private providers(images: boolean): Map<string, Provider> {
    const available = new Map<string, Provider>([
      ['brave', brave],
      ['tavily', tavily],
      ['searxng', searxng],
      ['duckduckgo', query => this.tryDuckDuckGoSearch(query)],
    ]);
    if (!images) {
      available.set('browser-bing', query => this.tryBrowserBingSearch(query));
      available.set('browser-brave', query => this.tryBrowserBraveSearch(query));
    }
    const legacy = process.env.FORCE_MULTI_ENGINE_SEARCH === 'true' && !images;
    const fallback = legacy ? 'browser-bing,browser-brave,duckduckgo' : 'duckduckgo';
    const configured = process.env.OPENAGENT_WEB_SEARCH_PROVIDER ?? fallback;
    const providers = new Map<string, Provider>();
    for (const entry of configured.split(',')) {
      const name = entry.trim().toLowerCase();
      if (images && ['browser-bing', 'browser-brave'].includes(name)) continue;
      const provider = available.get(name);
      if (!provider) throw new RangeError('Invalid web search provider configuration');
      providers.set(name, provider);
    }
    return providers;
  }

  async search(options: SearchOptions): Promise<SearchResultWithMetadata> {
    const query = options.query?.trim();
    const images = options.kind === 'images';
    const numResults = options.numResults ?? 5;
    if (!query || query.length > 1000) throw new RangeError('Invalid search query');
    if (options.kind && !['images', 'web'].includes(options.kind)) throw new RangeError('Invalid search kind');
    if (!Number.isInteger(numResults) || numResults < 1 || numResults > (images ? 50 : 10)) {
      throw new RangeError('Invalid result count');
    }
    if (options.country && !/^[a-z]{2}$/i.test(options.country)) throw new RangeError('Invalid country code');
    if (options.language && !/^[a-z]{2,3}(?:-[a-z]{2})?$/i.test(options.language)) throw new RangeError('Invalid language code');
    const country = options.country?.toUpperCase();
    const language = options.language?.toLowerCase().split('-')[0];
    const site = images ? undefined : explicitSite(query);
    const providers = this.providers(images);
    const timeout = options.timeout ?? webLimit('OPENAGENT_WEB_TIMEOUT_MS', 15000);
    const end = Date.now() + timeout;
    const signal = deadline(options.signal, timeout);

    return this.slots.run(signal, async () => {
      let best: SearchResultWithMetadata | undefined;
      const failures = new Set<UpstreamFailure>();
      let remaining = providers.size;
      for (const [name, search] of providers) {
        signal.throwIfAborted();
        // Reserve time for the other explicitly configured providers.
        const budget = Math.max(1, Math.floor((end - Date.now()) / remaining--));
        // The last provider shares the overall timer. A separate timer rounded
        // down by 1ms could otherwise turn a deadline into a provider failure.
        const attempt = remaining === 0 ? signal : deadline(signal, budget);
        try {
          // These providers already return a page of candidates. Examine more
          // rows locally without widening API requests, retries or timeouts.
          const page = name === 'browser-bing' || name === 'browser-brave' || name === 'duckduckgo' || name === 'searxng';
          const candidates = await search({ query, numResults: site && page ? 50 : numResults,
            country, language, kind: options.kind, signal: attempt });
          attempt.throwIfAborted();
          const results = site ? candidates.filter(row => withinSite(row, site)).slice(0, numResults) : candidates;
          if (!best || results.length > best.results.length) {
            const engine = name === 'browser-bing' ? 'Browser Bing' : name === 'browser-brave' ? 'Browser Brave' : name;
            best = { results, engine };
          }
          if (results.length && process.env.FORCE_MULTI_ENGINE_SEARCH !== 'true') break;
        } catch (error) {
          // Never pass upstream request configs, credentials or query URLs to a client.
          signal.throwIfAborted();
          failures.add(upstreamFailure(attempt.aborted ? attempt.reason : error));
        }
      }
      if (!best) throw new SearchUnavailableError([...failures]);
      return best;
    });
  }

  private async tryDuckDuckGoSearch(query: Query) {
    try { return await duckduckgo(query); }
    catch (error) {
      // Retry one transient, unmetered HTML GET within the original budget.
      // No replays of image workflows, denials, challenges or rate limits.
      if (query.kind === 'images' || !isAxiosError(error)) throw error;
      if (error.response ? ![500, 502, 503, 504].includes(error.response.status) || error.response.headers?.['retry-after']
        : !['EAI_AGAIN', 'ECONNRESET', 'ETIMEDOUT'].includes(error.code ?? '')) throw error;
      await sleep(180, undefined, { signal: query.signal });
      return duckduckgo(query);
    }
  }

  private async searchHtml(base: string, query: Query): Promise<string> {
    const url = new URL(base);
    url.searchParams.set('q', query.query);
    return withPage(this.browserPool, query.signal, async page => {
      await page.route('**/*', route => {
        const request = route.request();
        if (request.method() !== 'GET' || ['media', 'image', 'font'].includes(request.resourceType())) {
          return route.abort();
        }
        return route.continue();
      });
      const response = await page.goto(url.href, { waitUntil: 'domcontentloaded' });
      if (!response?.ok()) throw new SearchUnavailableError();
      return page.content();
    }, query.language);
  }

  private async tryBrowserBingSearch(query: Query): Promise<SearchResult[]> {
    const html = await this.searchHtml('https://www.bing.com/search', query);
    const $ = load(html);
    const rows = $('.b_algo').toArray().map(element => {
      const link = $(element).find('h2 a').first();
      return { title: link.text(), url: bingDestination(link.attr('href')), snippet: $(element).find('p').first().text() };
    });
    return hits(rows, query.numResults);
  }

  private async tryBrowserBraveSearch(query: Query): Promise<SearchResult[]> {
    const html = await this.searchHtml('https://search.brave.com/search', query);
    return this.parseBraveResults(html, query.numResults);
  }

  private parseBraveResults(html: string, maxResults: number): SearchResult[] {
    const $ = load(html);
    const rows = $('[data-type="web"],.result,.fdb').toArray().map(element => {
      const primary = $(element).find('.search-snippet-title').first();
      const anchor = primary.length ? primary.closest('a[href]') : $(element).find('h2 a,.title a,.result-title a,.snippet-title a').first();
      const href = anchor.attr('href') ?? '';
      const citation = anchor.find('cite.snippet-url').first().text();
      return {
        title: primary.text() || anchor.text(),
        url: this.braveResultUrl(href, citation),
        snippet: $(element).find('.snippet-content,.snippet,.description,p').first().text(),
      };
    });
    return hits(rows, maxResults);
  }

  private braveResultUrl(href: string, citation: string): string | undefined {
    const wrapped = href.startsWith('/go/v1#');
    const [destination, ...path] = wrapped ? citation.split('›').map(part => part.trim()) : [href];
    const candidate = resultUrl(destination.startsWith('//') ? 'https:' + destination : destination);
    if (!candidate) return;
    const url = new URL(candidate);
    if (wrapped && path.length && path.every(part =>
      /^[\w~.!$&'()+,;=:@%-]+$/.test(part) && !['.', '..'].includes(part) && !part.includes('...'))) {
      url.pathname = url.pathname.replace(/\/$/, '') + '/' + path.join('/');
    }
    return url.href;
  }

  async closeAll(): Promise<void> {
    await this.browserPool.closeAll();
  }
}
