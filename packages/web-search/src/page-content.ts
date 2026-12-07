import * as cheerio from 'cheerio';
import type { ExtractedPage } from './types.js';

// Response typing and image validation live in `public-media`; these names
// stay importable from here, where 1.0.0-beta.6 first published them.
export { DEFAULT_MAX_IMAGE_BYTES, UnsupportedContentError, classifyResponseBody, sniffImageMimeType } from './public-media.js';

/** Metadata is read before body cleanup; a URL is never a document title. */
export function documentTitle(html: string): string | null {
  const title = cheerio.load(html)('head title').first().text().replace(/\s+/gu, ' ').trim();
  return title ? title.slice(0, 1024) : null;
}

export function formatPageContent(url: string, page: ExtractedPage, maxContentLength?: number): string {
  if (page.image) {
    return `**Image from: ${url}**\n\n**MIME Type:** ${page.image.mimeType}\n**Size:** ${page.image.bytes} bytes`;
  }
  const { content, title } = page;
  const wordCount = content.split(/\s+/u).filter(Boolean).length;
  let result = `**Page Content from: ${url}**\n\n`;
  result += `**Title:** ${title ?? 'Unavailable (no document title)'}\n`;
  result += `**Word Count:** ${wordCount}\n`;
  result += `**Content Length:** ${content.length} characters\n\n`;
  if (maxContentLength && content.length > maxContentLength) {
    return result + `**Content (truncated at ${maxContentLength} characters):**\n${content.substring(0, maxContentLength)}\n\n[Content truncated at ${maxContentLength} characters]`;
  }
  return result + `**Content:**\n${content}`;
}

export type PageContentBlock =
  | { type: 'text'; text: string }
  | { type: 'image'; data: string; mimeType: string };

/** MCP content blocks for one page: a text summary, plus the image itself when the URL is one. */
export function pageContentBlocks(url: string, page: ExtractedPage, maxContentLength?: number): PageContentBlock[] {
  const blocks: PageContentBlock[] = [{ type: 'text', text: formatPageContent(url, page, maxContentLength) }];
  if (page.image) blocks.push({ type: 'image', data: page.image.data, mimeType: page.image.mimeType });
  return blocks;
}
