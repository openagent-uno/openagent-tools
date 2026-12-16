import axios, { type AxiosRequestConfig } from 'axios';
import { load } from 'cheerio';
import type { SearchOptions, SearchResult } from './types.js';
import { UpstreamStatusError } from './upstream-failure.js';
import { cleanText, resultUrl } from './utils.js';

export interface Query extends SearchOptions {
  numResults: number;
  signal: AbortSignal;
}

interface Candidate {
  title?: unknown;
  url?: unknown;
  snippet?: unknown;
  thumbnail?: unknown;
  source?: unknown;
}

function text(value: unknown, length: number): string {
  if (typeof value !== 'string') return '';
  const plain = value.includes('<') || value.includes('&') ? load(value, {}, false).text() : value;
  return cleanText(plain, length);
}

export function hits(candidates: Candidate[], limit: number): SearchResult[] {
  const results: SearchResult[] = [];
  const seen = new Set<string>();
  for (const row of candidates) {
    const url = resultUrl(row.url);
    if (!url || seen.has(url)) continue;
    seen.add(url);
    const source = resultUrl(row.source);
    const thumbnail = resultUrl(row.thumbnail);
    results.push({
      title: text(row.title, 256) || new URL(source || url).hostname,
      url,
      description: text(row.snippet, 640),
      ...(thumbnail && { thumbnail }),
      ...(source && { source }),
      fullContent: '',
      contentPreview: '',
      wordCount: 0,
      timestamp: new Date().toISOString(),
      fetchStatus: 'success',
    });
    if (results.length === limit) break;
  }
  return results;
}

// Only the operator selects a provider and its endpoint. Do not forward a
// provider secret (or the query) to a redirect target or a system proxy.
async function request<T>(url: string, signal: AbortSignal, options: AxiosRequestConfig): Promise<T> {
  const response = await axios.request<T>({
    url, signal, proxy: false, maxRedirects: 0, maxContentLength: 2 * 1024 * 1024,
    ...options,
  });
  if (response.status !== 200) throw new UpstreamStatusError(response.status);
  return response.data;
}

function key(name: string): string {
  const value = process.env[name]?.trim();
  if (!value) throw new Error('Search provider is not configured');
  return value;
}

interface BraveHit {
  title?: string;
  url: string;
  description?: string;
  thumbnail?: { src?: string };
  properties?: { url?: string };
}

export async function brave(query: Query): Promise<SearchResult[]> {
  const images = query.kind === 'images';
  const endpoint = images ? 'images' : 'web';
  type Response = { results?: BraveHit[]; web?: { results: BraveHit[] } };
  const data = await request<Response>('https://api.search.brave.com/res/v1/' + endpoint + '/search', query.signal, {
    headers: { 'X-Subscription-Token': key('BRAVE_SEARCH_API_KEY') },
    params: {
      q: query.query, country: query.country, search_lang: query.language,
      count: Math.min(query.numResults, images ? 50 : 20), safesearch: 'strict',
    },
  });
  const rows = images ? data.results : data.web?.results;
  if (!Array.isArray(rows)) throw new Error('Missing search results');
  return hits(rows.map(row => ({
    title: row.title, snippet: row.description, thumbnail: row.thumbnail?.src,
    url: images ? row.properties?.url : row.url, source: images ? row.url : undefined,
  })), query.numResults);
}

interface TavilyResponse {
  results: Array<{ url: string; title: string; content: string }>;
  images?: Array<string | { url: string; description?: string }>;
}

export async function tavily(query: Query): Promise<SearchResult[]> {
  const images = query.kind === 'images';
  const country = query.country && new Intl.DisplayNames('en', { type: 'region' }).of(query.country)?.toLowerCase();
  const data = await request<TavilyResponse>('https://api.tavily.com/search', query.signal, {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + key('TAVILY_API_KEY') },
    data: {
      query: query.query, max_results: Math.min(20, query.numResults), country, language: query.language,
      search_depth: 'basic', include_images: images, safe_search: true,
    },
  });
  if (images) {
    if (!Array.isArray(data.images)) throw new Error('Missing image results');
    return hits(data.images.map(image => typeof image === 'string'
      ? { url: image }
      : { url: image.url, title: image.description }), query.numResults);
  }
  return hits(data.results.map(row => ({ ...row, snippet: row.content })), query.numResults);
}

interface SearxHit {
  title: string;
  url: string;
  content?: string;
  img_src?: string;
  thumbnail_src?: string;
  thumbnail?: string;
}

export async function searxng(query: Query): Promise<SearchResult[]> {
  const base = new URL(key('SEARXNG_URL'));
  if (!['https:', 'http:'].includes(base.protocol) || base.username || base.password || base.search || base.hash) {
    throw new Error('Invalid SearXNG endpoint');
  }
  base.pathname = base.pathname.replace(/\/?$/, '/search');
  const images = query.kind === 'images';
  const language = query.language && query.country ? query.language + '-' + query.country : query.language;
  const data = await request<{ results: SearxHit[] }>(base.href, query.signal, {
    params: { q: query.query, format: 'json', categories: images ? 'images' : 'general', language, safesearch: 2 },
  });
  return hits(data.results.map(row => ({
    title: row.title, snippet: row.content, thumbnail: row.thumbnail_src || row.thumbnail,
    url: images ? row.img_src : row.url, source: images ? row.url : undefined,
  })), query.numResults);
}

export async function duckduckgo(query: Query): Promise<SearchResult[]> {
  const q = query.query;
  const locale = query.country && query.language ? query.country.toLowerCase() + '-' + query.language : undefined;
  const headers = { 'User-Agent': 'Mozilla/5.0 (compatible; OpenAgent Web Search)', 'Accept-Language': query.language };
  if (query.kind === 'images') {
    const html = await request<string>('https://duckduckgo.com/', query.signal, {
      headers, params: { q }, responseType: 'text',
    });
    const vqd = html.match(/\bvqd\s*=\s*["']([^"']{1,256})["']/)?.[1];
    if (!vqd) throw new Error('Image search unavailable');
    type Image = { image: string; url?: string; title?: string; thumbnail?: string };
    const data = await request<{ results: Image[] }>('https://duckduckgo.com/i.js', query.signal, {
      headers, params: { l: locale ?? 'us-en', o: 'json', q, vqd, f: ',,,,,', p: 1 },
    });
    return hits(data.results.map(row => ({
      title: row.title, url: row.image, thumbnail: row.thumbnail, source: row.url,
    })), query.numResults);
  }
  const html = await request<string>('https://html.duckduckgo.com/html/', query.signal, {
    params: { q, kl: locale }, headers, responseType: 'text',
  });
  const $ = load(html);
  if (!$('.result, .no-results').length) throw new Error('Search page unavailable');
  const rows: Candidate[] = [];
  $('.result:not(.result--ad)').each((_, element) => {
    const link = $(element).find('.result__title a, a.result__a').first();
    const href = link.attr('href');
    if (!href) return;
    const url = new URL(href, 'https://duckduckgo.com');
    const wrapped = url.hostname === 'duckduckgo.com' && url.pathname === '/l/';
    rows.push({
      title: link.text(),
      url: wrapped ? url.searchParams.get('uddg') : url.href,
      snippet: $(element).find('.result__snippet').text(),
    });
  });
  return hits(rows, query.numResults);
}
