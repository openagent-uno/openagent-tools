#!/usr/bin/env node
import { createRequire } from 'node:module';
import { McpServer } from '@modelcontextprotocol/sdk/server/mcp.js';
import { StdioServerTransport } from '@modelcontextprotocol/sdk/server/stdio.js';
import { z } from 'zod';
import { EnhancedContentExtractor } from './enhanced-content-extractor.js';
import { pageContentBlocks, type PageContentBlock } from './page-content.js';
import { RateLimiter } from './rate-limiter.js';
import { SearchEngine } from './search-engine.js';
import type { SearchResult } from './types.js';
import { deadline } from './web-limits.js';

const { version } = createRequire(import.meta.url)('../package.json');
const server = new McpServer({ name: 'web-search-mcp', version });
const engine = new SearchEngine();
const reader = new EnhancedContentExtractor();
const rate = new RateLimiter();
const shutdown = new AbortController();

const integer = (minimum: number, maximum: number) => z.union([
  z.number().int().min(minimum).max(maximum),
  z.string().regex(/^\d+$/).refine(value => Number(value) >= minimum && Number(value) <= maximum),
]);
const boolean = z.union([z.boolean(), z.enum(['true', 'false'])]);
const query = {
  query: z.string().trim().min(1).max(1000),
  country: z.string().regex(/^[a-z]{2}$/i).optional(),
  language: z.string().regex(/^[a-z]{2,3}(-[a-z]{2})?$/i).optional(),
};
const maxContentLength = integer(0, Number.MAX_SAFE_INTEGER).optional()
  .describe('Maximum text characters per page. Omit for a concise excerpt or pass 0 for the host limit.');
const limit = integer(1, 10).default(5);

function formatResults(rows: SearchResult[]): string {
  if (!rows.length) return 'No results found.';
  return rows.map((row, index) => {
    const lines = ['**' + (index + 1) + '. ' + row.title + '**', 'URL: ' + row.url];
    if (row.description) lines.push('Description: ' + row.description);
    if (row.source) lines.push('Source: ' + row.source);
    if (row.thumbnail) lines.push('Thumbnail: ' + row.thumbnail);
    if (row.fullContent) lines.push('**Full Content:**\n' + row.fullContent);
    if (row.error) lines.push('**Content Extraction Failed:** ' + row.error);
    return lines.join('\n');
  }).join('\n\n');
}

async function run(caller: AbortSignal, fn: (signal: AbortSignal) => Promise<PageContentBlock[]>) {
  const signal = deadline(AbortSignal.any([caller, shutdown.signal]));
  try {
    const content = await fn(signal);
    signal.throwIfAborted();
    return { content };
  } catch (error) {
    // Axios errors contain provider headers. Only fixed error labels cross MCP.
    const code = error instanceof Error && 'code' in error ? String(error.code) : '';
    const safeCodes = ['blocked_url', 'response_too_large', 'unsupported_binary', 'image_too_large',
      'image_malformed', 'image_dimensions_exceeded', 'search_unavailable', 'web_search_quota'];
    const label = signal.aborted ? 'web_interrupted' : safeCodes.includes(code) ? code : 'web_unavailable';
    return { isError: true, content: [{ type: 'text' as const, text: label }] };
  }
}

server.registerTool('get-web-search-summaries', {
  description: 'Find public web sources and short excerpts. Use this first. Select images to return original image links, thumbnails and source pages.',
  inputSchema: { ...query, limit, kind: z.enum(['web', 'images']).default('web') },
}, (args, extra) => run(extra.signal, async signal => {
  const response = await rate.execute(() => engine.search({ ...args, numResults: Number(args.limit), signal }), signal);
  return [{ type: 'text', text: formatResults(response.results) }];
}));

server.registerTool('full-web-search', {
  description: 'Search the public web and read up to the requested number of pages. Use for detailed research.',
  inputSchema: { ...query, limit, includeContent: boolean.default(true), maxContentLength },
}, (args, extra) => run(extra.signal, async signal => {
  const count = Number(args.limit);
  const response = await rate.execute(() => engine.search({ ...args, numResults: count, signal }), signal);
  const rows = String(args.includeContent) === 'false' ? response.results
    : await reader.extractContentForResults(response.results, count, {
      signal, maxContentLength: Number(args.maxContentLength ?? 4000),
    });
  return [{ type: 'text', text: formatResults(rows) }];
}));

server.registerTool('get-single-web-page-content', {
  description: 'Read a public URL, including structured product metadata and images. Direct image and PDF responses are attachments. Set render=false for HTTP only.',
  inputSchema: { url: z.string().url().max(4096), maxContentLength, render: boolean.optional() },
}, (args, extra) => run(extra.signal, async signal => {
  const page = await reader.extractPage({
    url: args.url, maxContentLength: Number(args.maxContentLength ?? 12000),
    render: String(args.render) !== 'false', signal, includePdf: true,
  });
  return pageContentBlocks(page.finalUrl ?? args.url, page);
}));

async function close() {
  if (shutdown.signal.aborted) return;
  shutdown.abort();
  await Promise.all([reader.closeAll(), engine.closeAll(), server.close()]);
}

process.once('SIGINT', close);
process.once('SIGTERM', close);
process.stdin.once('end', close);
server.connect(new StdioServerTransport()).catch(async () => {
  process.exitCode = 1;
  await close();
});
