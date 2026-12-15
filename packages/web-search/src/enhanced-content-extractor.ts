import type { AxiosResponse } from 'axios';
import type { Page } from 'playwright';
import { BrowserPool } from './browser-pool.js';
import { documentFilename, parseDocument, pdfAttachment } from './document.js';
import {
  DEFAULT_MAX_IMAGE_BYTES, DEFAULT_MAX_IMAGE_PIXELS, DEFAULT_MAX_IMAGE_SIDE,
  UnsupportedContentError, classifyResponseBody,
} from './public-media.js';
import { streamAttachment } from './stream-media.js';
import { withPage } from './render.js';
import type { ContentExtractionOptions, ExtractedPage, SearchResult, WebAttachment } from './types.js';
import {
  BlockedUrlError, DEFAULT_MAX_RESPONSE_BYTES, ResponseTooLargeError,
  type UrlGuardOptions, fetchPublicPage,
} from './url-guard.js';
import { generateTimestamp, getContentPreview, getWordCount, isPdfUrl } from './utils.js';
import { deadline, Slots, webLimit } from './web-limits.js';

type DocumentResponse = AxiosResponse<Buffer>;
type RenderOptions = ContentExtractionOptions & { document?: DocumentResponse; initialText?: string };

const officeTypes = new Map([
  ['docx', 'application/vnd.openxmlformats-officedocument.wordprocessingml.document'],
  ['xlsx', 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'],
  ['pptx', 'application/vnd.openxmlformats-officedocument.presentationml.presentation'],
  ['odt', 'application/vnd.oasis.opendocument.text'],
  ['ods', 'application/vnd.oasis.opendocument.spreadsheet'],
  ['odp', 'application/vnd.oasis.opendocument.presentation'],
]);

// Transport a recognized document as untrusted bytes. Never expand an archive
// or execute macros in the network service. Consumers must bound extraction.
function officeAttachment(url: string, bytes: Buffer, type: string): WebAttachment | undefined {
  const declared = type.split(';', 1)[0].trim().toLowerCase();
  const name = new URL(url).pathname.split('/').pop() ?? '';
  const suffix = /\.([a-z]+)$/i.exec(name)?.[1].toLowerCase();
  const extension = !declared || declared === 'application/octet-stream'
    ? suffix : [...officeTypes].find(([, mime]) => mime === declared)?.[0];
  const mimeType = extension && officeTypes.get(extension);
  if (!extension || !mimeType) return undefined;
  const maxBytes = webLimit('MAX_OFFICE_BYTES', 10 * 1024 * 1024);
  if (bytes.length > maxBytes) throw new ResponseTooLargeError(url, maxBytes);
  const marker = extension === 'docx' ? 'word/document.xml' : extension === 'xlsx'
    ? 'xl/workbook.xml' : extension === 'pptx' ? 'ppt/presentation.xml' : 'content.xml';
  // ZIP magic, the expected document part and an end-of-central-directory
  // record distinguish these containers from generic binary or truncated data.
  if (bytes.length < 52 || bytes.readUInt32LE() !== 0x04034b50 || !bytes.includes(marker) ||
      !bytes.subarray(-65557).includes('PK\x05\x06') || bytes.includes('vbaProject.bin')) {
    throw new UnsupportedContentError(url, mimeType, 'Unsupported office document');
  }
  const filename = documentFilename(url, extension);
  return { mimeType, filename, data: bytes.toString('base64') };
}

export class EnhancedContentExtractor {
  private readonly defaultTimeout = webLimit('DEFAULT_TIMEOUT', 15000);
  private readonly maxContentLength = webLimit('MAX_CONTENT_LENGTH', 500000);
  private readonly imageLimits = {
    maxImageBytes: webLimit('MAX_IMAGE_BYTES', DEFAULT_MAX_IMAGE_BYTES),
    maxImageSide: webLimit('MAX_IMAGE_SIDE', DEFAULT_MAX_IMAGE_SIDE),
    maxImagePixels: webLimit('MAX_IMAGE_PIXELS', DEFAULT_MAX_IMAGE_PIXELS),
  };
  private readonly maxResponseBytes = Math.max(
    webLimit('MAX_RESPONSE_BYTES', DEFAULT_MAX_RESPONSE_BYTES), this.imageLimits.maxImageBytes,
  );
  private readonly maxPdfBytes = webLimit('MAX_PDF_BYTES', 5 * 1024 * 1024);
  private readonly browserPool: BrowserPool;
  private readonly browserSlots = new Slots(2);
  private readonly readSlots = new Slots(5);

  constructor(private readonly urlGuard: UrlGuardOptions = {}) {
    this.browserPool = new BrowserPool({ urlGuard });
  }

  async extractContent(options: ContentExtractionOptions): Promise<string> {
    const page = await this.extractPage({ ...options, includePdf: false, includeOffice: false, includeMedia: false });
    if (page.image) {
      throw new UnsupportedContentError(options.url, page.image.mimeType, 'Image has no text content', 'image_without_text');
    }
    return page.content;
  }

  private limit(length?: number): number {
    if (length === undefined || length === 0) return this.maxContentLength;
    if (!Number.isSafeInteger(length) || length < 1) throw new RangeError('Invalid character limit');
    return Math.min(length, this.maxContentLength);
  }

  private async fetchDocument(url: string, signal: AbortSignal): Promise<DocumentResponse> {
    const response = await fetchPublicPage(url, {
      signal,
      headers: { 'User-Agent': 'Mozilla/5.0 (compatible; OpenAgent Web Reader)' },
      responseType: 'arraybuffer',
      maxContentLength: this.maxResponseBytes,
      validateStatus: status => status >= 200 && status < 400,
    }, this.urlGuard);
    signal.throwIfAborted();
    return response;
  }

  async extractPage(options: ContentExtractionOptions): Promise<ExtractedPage> {
    const signal = deadline(options.signal, options.timeout ?? this.defaultTimeout);
    const limit = this.limit(options.maxContentLength);
    try {
      return await this.readSlots.run(signal, async () => {
        const response = await this.fetchDocument(options.url, signal);
        const url = response.config.url ?? options.url;
        const destination = url === options.url ? {} : { finalUrl: url };
        if (options.includePdf && response.data.subarray(0, 5).toString() === '%PDF-') {
          if (response.data.length > this.maxPdfBytes) throw new ResponseTooLargeError(url, this.maxPdfBytes);
          const pdf = pdfAttachment(response.data, url);
          if (!pdf) throw new UnsupportedContentError(url, 'application/pdf', 'Incomplete PDF');
          return { content: '', title: null, pdf, ...destination };
        }
        const type = String(response.headers['content-type'] ?? '');
        const office = options.includeOffice && officeAttachment(url, response.data, type);
        if (office) return { content: '', title: null, office, ...destination };
        const media = options.includeMedia && streamAttachment(url, response.data, type);
        if (media) return { content: '', title: null, media, ...destination };
        const body = classifyResponseBody(url, response.data, type, this.imageLimits);
        if ('image' in body) return { content: '', title: null, image: body.image, ...destination };
        if (/^(?:text\/plain|application\/json)\b/i.test(type)) {
          return { content: body.text.slice(0, limit), title: null, truncated: body.text.length > limit, ...destination };
        }

        // Decide whether this is a script shell before applying a small user
        // limit. A useful short page, image or structured offer needs no browser.
        const page = parseDocument(body.text, url, Math.max(256, limit));
        signal.throwIfAborted();
        const needsScript = !page.product && page.content.length < 256 && (
          /(?:please |must )?enable javascript|javascript (?:is )?required/i.test(page.content) ||
          (page.content.length < 100 && /<script\b(?![^>]*application\/(?:ld\+)?json)/i.test(body.text))
        );
        if (needsScript && options.render !== false) {
          const rendered = await this.extractPageWithBrowser({
            ...options, url, signal, document: response, initialText: page.content,
          });
          return { ...rendered, ...destination };
        }
        if (page.content.length > limit) {
          page.content = page.content.slice(0, limit);
          page.truncated = true;
        }
        return { ...page, ...destination };
      });
    } catch (error) {
      signal.throwIfAborted();
      throw error;
    }
  }

  private async extractWithBrowser(options: ContentExtractionOptions): Promise<string> {
    return (await this.extractPageWithBrowser(options)).content;
  }

  private async extractPageWithBrowser(options: RenderOptions): Promise<ExtractedPage> {
    const signal = deadline(options.signal, options.timeout ?? this.defaultTimeout);
    return this.browserSlots.run(signal, async () => {
      const render = () => withPage(this.browserPool, signal, async page => {
        await this.navigateGuarded(page, options.url, signal, options.document);
        // A visible but empty shell is not evidence that the application is ready.
        if (options.initialText !== undefined) {
          const ready = await page.waitForFunction(initialText => {
            const main = document.querySelector<HTMLElement>('main,[role="main"],article') ?? document.body;
            const current = main?.innerText.trim().replace(/\s+/g, ' ');
            return Boolean(current && current !== initialText);
          }, options.initialText, { timeout: 2500 }).catch(() => undefined);
          await ready?.dispose();
        }
        signal.throwIfAborted();
        const html = await page.content();
        if (Buffer.byteLength(html) > this.maxResponseBytes) {
          throw new ResponseTooLargeError(options.url, this.maxResponseBytes);
        }
        return parseDocument(html, options.url, this.limit(options.maxContentLength));
      });
      try {
        return await render();
      } catch (error) {
        signal.throwIfAborted();
        if (error instanceof BlockedUrlError || !(error instanceof Error) || !error.message.includes('ERR_HTTP2_PROTOCOL_ERROR')) {
          throw error;
        }
        return render();
      }
    });
  }

  /** Fulfil the initial navigation from the exact guarded HTTP response, so
   * a JS shell is never fetched twice. Only the selected public document may
   * execute. The pool's egress proxy checks every subrequest and redirect. */
  private async navigateGuarded(page: Page, url: string, signal: AbortSignal, document?: DocumentResponse): Promise<void> {
    const response = document ?? await this.fetchDocument(url, signal);
    const actual = new URL(response.config.url ?? url);
    actual.hash = '';
    let initial = true;
    let resources = 0;
    await page.context().routeWebSocket('**/*', socket => socket.close());
    await page.context().route('**/*', async route => {
      const request = route.request();
      if (request.method() !== 'GET' || signal.aborted) return route.abort();
      if (request.isNavigationRequest()) {
        if (!initial || request.frame() !== page.mainFrame() || request.url() !== actual.href) {
          return route.abort('blockedbyclient');
        }
        initial = false;
        const headers: Record<string, string> = {};
        for (const name of ['content-type', 'content-security-policy', 'referrer-policy', 'permissions-policy']) {
          const value = response.headers[name];
          if (typeof value === 'string') headers[name] = value;
        }
        return route.fulfill({ body: response.data, headers });
      }
      if (!['script', 'stylesheet', 'fetch', 'xhr'].includes(request.resourceType()) || ++resources > 64) {
        return route.abort();
      }
      return route.continue();
    });
    await page.goto(response.config.url ?? url, { waitUntil: 'domcontentloaded' });
  }

  async extractContentForResults(
    results: SearchResult[], targetCount = results.length,
    options: Omit<ContentExtractionOptions, 'url' | 'includePdf' | 'includeOffice' | 'includeMedia'> = {},
  ): Promise<SearchResult[]> {
    const outcomes = await Promise.allSettled(results.slice(0, targetCount).map(async row => {
      if (isPdfUrl(row.url)) return { ...row, error: 'PDF available through get-single-web-page-content' };
      const content = await this.extractContent({ ...options, url: row.url });
      return {
        ...row, fullContent: content, contentPreview: getContentPreview(content),
        wordCount: getWordCount(content), timestamp: generateTimestamp(), fetchStatus: 'success' as const,
      };
    }));
    options.signal?.throwIfAborted();
    return outcomes.map((outcome, index) => outcome.status === 'fulfilled'
      ? outcome.value
      : { ...results[index], fetchStatus: 'error', error: 'Content extraction failed' });
  }

  async closeAll(): Promise<void> {
    await this.browserPool.closeAll();
  }
}
