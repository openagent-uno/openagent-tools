import axios from 'axios';
import * as cheerio from 'cheerio';
import { BrowserContext, Page } from 'playwright';
import pLimit from 'p-limit';
import { ContentExtractionOptions, ExtractedPage, SearchResult } from './types.js';
import { cleanText, getWordCount, getContentPreview, generateTimestamp, isPdfUrl } from './utils.js';
import { documentTitle } from './page-content.js';
import { DEFAULT_MAX_IMAGE_BYTES, DEFAULT_MAX_IMAGE_PIXELS, DEFAULT_MAX_IMAGE_SIDE, ImageLimits, UnsupportedContentError, classifyResponseBody } from './public-media.js';
import { BrowserPool } from './browser-pool.js';
import { BlockedUrlError, DEFAULT_MAX_RESPONSE_BYTES, MAX_REDIRECTS, ResponseTooLargeError, UrlGuardOptions, assertPublicHttpUrl, fetchPublicPage } from './url-guard.js';

export class EnhancedContentExtractor {
  private readonly defaultTimeout: number;
  private readonly maxContentLength: number;
  private readonly imageLimits: Required<ImageLimits>;
  private readonly maxResponseBytes: number;
  private browserPool: BrowserPool;
  private fallbackThreshold: number;
  private readonly urlGuard: UrlGuardOptions;
  private readonly browserLimit = pLimit(2);

  constructor(urlGuard: UrlGuardOptions = {}) {
    this.urlGuard = urlGuard;
    this.defaultTimeout = parseInt(process.env.DEFAULT_TIMEOUT || '6000', 10);
    
    // Read MAX_CONTENT_LENGTH from environment variable, fallback to 500KB
    const envMaxLength = process.env.MAX_CONTENT_LENGTH;
    this.maxContentLength = envMaxLength ? parseInt(envMaxLength, 10) : 500000;
    
    // Validate the parsed value
    if (isNaN(this.maxContentLength) || this.maxContentLength < 0) {
      console.warn(`[EnhancedContentExtractor] Invalid MAX_CONTENT_LENGTH value: ${envMaxLength}, using default 500000`);
      this.maxContentLength = 500000;
    }
    
    const envLimit = (name: string, fallback: number): number => {
      const value = parseInt(process.env[name] || '', 10);
      return value > 0 ? value : fallback;
    };
    this.imageLimits = {
      maxImageBytes: envLimit('MAX_IMAGE_BYTES', DEFAULT_MAX_IMAGE_BYTES),
      maxImageSide: envLimit('MAX_IMAGE_SIDE', DEFAULT_MAX_IMAGE_SIDE),
      maxImagePixels: envLimit('MAX_IMAGE_PIXELS', DEFAULT_MAX_IMAGE_PIXELS),
    };
    // Ceiling on the bytes buffered from one HTTP response, whatever its type.
    // It never undercuts the image limit, so a permitted image is not cut off.
    this.maxResponseBytes = Math.max(envLimit('MAX_RESPONSE_BYTES', DEFAULT_MAX_RESPONSE_BYTES), this.imageLimits.maxImageBytes);

    this.browserPool = new BrowserPool();
    this.fallbackThreshold = parseInt(process.env.BROWSER_FALLBACK_THRESHOLD || '3', 10);
    
    console.log(`[EnhancedContentExtractor] Configuration: timeout=${this.defaultTimeout}, maxContentLength=${this.maxContentLength}, fallbackThreshold=${this.fallbackThreshold}`);
  }

  async extractContent(options: ContentExtractionOptions): Promise<string> {
    const page = await this.extractPage(options);
    if (page.image) {
      // This API can only return text; an image has none to report.
      throw new UnsupportedContentError(options.url, page.image.mimeType, `${page.image.mimeType} image has no text content`, 'image_without_text');
    }
    return page.content;
  }

  /** Extract title and body, or a supported raster image, from the same guarded HTTP response or browser DOM. */
  async extractPage(options: ContentExtractionOptions): Promise<ExtractedPage> {
    const { url } = options;
    
    console.log(`[EnhancedContentExtractor] Starting extraction for: ${url}`);

    // Refuse non-http(s) and non-public destinations before either client
    // runs. A refusal is final: the browser fallback below is never a way
    // around it (its JS-heavy-site test matches on substrings anywhere in
    // the URL, so `http://169.254.169.254/?twitter.com` would qualify).
    await assertPublicHttpUrl(url, this.urlGuard);

    // First, try with regular HTTP client (faster)
    try {
      const page = await this.extractPageWithAxios(options);
      console.log(`[EnhancedContentExtractor] Successfully extracted with axios: ${page.content.length} chars`);
      return page;
    } catch (error) {
      console.log(`[EnhancedContentExtractor] Axios failed: ${error instanceof Error ? error.message : 'Unknown error'}`);
      // A guard refusal, an unsupported body and a body above the response
      // ceiling are final: the browser fallback is never a second, unbounded
      // way to read the same response.
      if (error instanceof BlockedUrlError || error instanceof UnsupportedContentError || error instanceof ResponseTooLargeError) {
        throw error;
      }

      // Check if this looks like a case where browser would help
      if (this.shouldUseBrowser(error, url)) {
        console.log(`[EnhancedContentExtractor] Falling back to headless browser for: ${url}`);
        try {
          const page = await this.extractPageWithBrowser(options);
          console.log(`[EnhancedContentExtractor] Successfully extracted with browser: ${page.content.length} chars`);
          return page;
        } catch (browserError) {
          console.error(`[EnhancedContentExtractor] Browser extraction also failed:`, browserError);
          throw new Error(`Both axios and browser extraction failed for ${url}`);
        }
      } else {
        throw error;
      }
    }
  }

  private async extractPageWithAxios(options: ContentExtractionOptions): Promise<ExtractedPage> {
    const { url, timeout = this.defaultTimeout, maxContentLength = this.maxContentLength } = options;
    
    const response = await fetchPublicPage(url, {
      headers: this.getRandomHeaders(),
      timeout,
      responseType: 'arraybuffer',
      // Bytes buffered from the response. The `maxContentLength` option counts
      // extracted characters and is applied to the text below.
      maxContentLength: this.maxResponseBytes,
      validateStatus: (status: number) => status < 400,
    }, this.urlGuard);

    // The body arrives as bytes so its type is decided here, from the same
    // guarded response: an image is returned as an image, never as text.
    const body = classifyResponseBody(url, response.data, response.headers['content-type'], this.imageLimits);
    if ('image' in body) {
      return { content: '', title: null, image: body.image };
    }
    const html = body.text;

    let content = this.parseContent(html);

    // Truncate content if it exceeds the limit (instead of axios throwing an error)
    if (maxContentLength && content.length > maxContentLength) {
      console.log(`[EnhancedContentExtractor] Content truncated from ${content.length} to ${maxContentLength} characters for ${url}`);
      content = content.substring(0, maxContentLength);
    }
    
    // Check if we got a meaningful response
    if (this.isLowQualityContent(content)) {
      throw new Error('Low quality content detected - likely bot detection');
    }
    
    return { content, title: documentTitle(html) };
  }

  private async extractWithBrowser(options: ContentExtractionOptions): Promise<string> {
    return (await this.extractPageWithBrowser(options)).content;
  }

  private async extractPageWithBrowser(options: ContentExtractionOptions): Promise<ExtractedPage> {
    return this.browserLimit(() => this.extractBrowserRequest(options));
  }

  private async extractBrowserRequest(options: ContentExtractionOptions): Promise<ExtractedPage> {
    const { url, timeout = this.defaultTimeout } = options;
    
    const browser = await this.browserPool.getBrowser();
    const browserType = this.browserPool.getLastUsedBrowserType();
    let context: BrowserContext | undefined;
    
    try {
      // Create context options based on browser capabilities
      const baseContextOptions = {
        userAgent: this.getRandomUserAgent(),
        viewport: this.getRandomViewport(),
        locale: 'en-US',
        timezoneId: this.getRandomTimezone(),
        // Simulate real device characteristics
        deviceScaleFactor: Math.random() > 0.5 ? 1 : 2,
        hasTouch: Math.random() > 0.7,
      };

      // Firefox doesn't support isMobile option - check multiple ways to ensure detection
      const isFirefox = browserType === 'firefox' || 
                       browserType.includes('firefox') || 
                       browser.constructor.name.toLowerCase().includes('firefox');
      
      const contextOptions = isFirefox
        ? baseContextOptions 
        : { ...baseContextOptions, isMobile: Math.random() > 0.8 };

      // Create a new context for each request (isolation)
      context = await browser.newContext(contextOptions);

      // Add stealth scripts to avoid detection
      await context.addInitScript(() => {
        // Remove webdriver property
        Object.defineProperty(navigator, 'webdriver', {
          get: () => undefined,
        });

        // Mock plugins
        Object.defineProperty(navigator, 'plugins', {
          get: () => [1, 2, 3, 4, 5],
        });

        // Mock languages
        Object.defineProperty(navigator, 'languages', {
          get: () => ['en-US', 'en'],
        });

        // Mock permissions
        const originalQuery = window.navigator.permissions.query;
        window.navigator.permissions.query = (parameters) => (
          parameters.name === 'notifications' ?
            Promise.resolve({ state: 'default' } as unknown as PermissionStatus) :
            originalQuery(parameters)
        );

        // Remove automation indicators
        const windowWithChrome = window as any;
        if (windowWithChrome.chrome) {
          delete windowWithChrome.chrome.app;
          delete windowWithChrome.chrome.runtime;
        }
      });

      const page = await context.newPage();

      // Navigate with realistic options and better error handling
      console.log(`[BrowserExtractor] Navigating to ${url}`);

      try {
        // Reduced timeout, max 8 seconds
        await this.navigateGuarded(page, url, Math.min(timeout, 8000));
      } catch (gotoError) {
        if (gotoError instanceof BlockedUrlError) {
          throw gotoError;
        }
        // Handle specific protocol errors
        const errorMessage = gotoError instanceof Error ? gotoError.message : String(gotoError);
        
        if (errorMessage.includes('ERR_HTTP2_PROTOCOL_ERROR') || errorMessage.includes('HTTP2')) {
          console.log(`[BrowserExtractor] HTTP/2 error detected, trying with HTTP/1.1`);
          
          // Create a new context with HTTP/1.1 preference
          await context.close();
          context = undefined;
          const http1Context = await browser.newContext({
            userAgent: this.getRandomUserAgent(),
            viewport: this.getRandomViewport(),
            locale: 'en-US',
            timezoneId: this.getRandomTimezone(),
            extraHTTPHeaders: {
              'Connection': 'keep-alive',
              'Upgrade-Insecure-Requests': '1'
            }
          });
          
          try {
            const http1Page = await http1Context.newPage();
            await this.navigateGuarded(http1Page, url, Math.min(timeout, 6000));
            const html = await http1Page.content();
            return { content: this.parseContent(html), title: documentTitle(html) };
          } finally {
            await http1Context.close().catch(error => console.error('Error closing alternate extraction context:', error));
          }
        } else {
          throw gotoError;
        }
      }

      // Quick human simulation - reduced time
      await page.mouse.move(Math.random() * 100, Math.random() * 100);
      
      // Reduced wait time for dynamic content
      await page.waitForTimeout(500 + Math.random() * 1000);

      // Quick check for main content without long wait
      try {
        await page.waitForSelector('article, main, .content, .post-content, .entry-content', {
          timeout: 2000
        });
      } catch {
        console.log(`[BrowserExtractor] No main content selector found, proceeding anyway`);
      }

      // Extract content using the same logic as axios version
      const html = await page.content();
      const content = this.parseContent(html);

      return { content, title: documentTitle(html) };

    } catch (error) {
      console.error(`[BrowserExtractor] Browser extraction failed for ${url}:`, error);
      throw error;
    } finally {
      await context?.close().catch(error => console.error('Error closing extraction context:', error));
    }
  }

  /**
   * Navigate *page* to *url* with every request checked by the URL guard.
   *
   * Playwright hands a redirect's follow-up request to `page.route` neither
   * when the handler continues nor when it fulfils with the 3xx itself, so a
   * route check alone would let a public page bounce the browser to
   * `169.254.169.254`. The main document is therefore fetched hop by hop
   * (`maxRedirects: 0`): a redirect aborts the navigation, its target is
   * validated, and only then is it navigated to. Sub-resources are checked
   * on their first URL; a page can read none of their redirect targets.
   */
  private async navigateGuarded(page: Page, url: string, timeout: number): Promise<void> {
    const mainFrame = page.mainFrame();
    let redirectTo: string | null = null;
    let refusal: unknown = null;

    await page.route('**/*', async (route) => {
      const request = route.request();
      // Block images, fonts, and other non-essential resources for faster loading
      if (['image', 'font', 'media'].includes(request.resourceType())) {
        await route.abort();
        return;
      }
      const isDocument = request.isNavigationRequest() && request.frame() === mainFrame;
      try {
        await assertPublicHttpUrl(request.url(), this.urlGuard);
      } catch (error) {
        if (isDocument) refusal = error;
        await route.abort('blockedbyclient');
        return;
      }
      if (!isDocument) {
        await route.continue();
        return;
      }
      let response;
      try {
        response = await route.fetch({ maxRedirects: 0 });
      } catch (error) {
        refusal = error;
        await route.abort('failed');
        return;
      }
      const location = response.headers()['location'];
      if (response.status() >= 300 && response.status() < 400 && location) {
        redirectTo = new URL(location, request.url()).href;
        await route.abort('aborted');
        return;
      }
      await route.fulfill({ response });
    });

    let target = url;
    for (let hop = 0; hop <= MAX_REDIRECTS; hop++) {
      redirectTo = null;
      refusal = null;
      try {
        await page.goto(target, { waitUntil: 'domcontentloaded', timeout });
        return;
      } catch (gotoError) {
        if (refusal !== null) throw refusal;
        if (redirectTo === null) throw gotoError;
        target = redirectTo;
      }
    }
    throw new Error(`Too many redirects (more than ${MAX_REDIRECTS}) starting at ${url}`);
  }

  private async simulateHumanBehavior(page: Page): Promise<void> {
    try {
      // Random mouse movements
      await page.mouse.move(
        Math.random() * 800,
        Math.random() * 600
      );

      // Random scroll (common human behavior)
      const scrollY = Math.random() * 500;
      await page.evaluate((y) => window.scrollTo(0, y), scrollY);

      // Small random delay
      await page.waitForTimeout(500 + Math.random() * 1000);

      // Sometimes click somewhere innocuous
      if (Math.random() > 0.7) {
        try {
          await page.click('body', { timeout: 1000 });
        } catch {
          // Ignore click failures
        }
      }
    } catch {
      // Ignore simulation errors
      console.log(`[BrowserExtractor] Behavior simulation failed, continuing`);
    }
  }

  private shouldUseBrowser(error: any, url: string): boolean {
    // A guard refusal is a decision about the destination, not a symptom of
    // bot detection: the browser would reach the same address.
    if (error instanceof BlockedUrlError || error instanceof UnsupportedContentError || error instanceof ResponseTooLargeError) {
      return false;
    }
    // Conditions where browser is likely to succeed where axios failed
    const indicators = [
      // HTTP status codes that suggest bot detection
      error.response?.status === 403,
      error.response?.status === 429,
      error.response?.status === 503,
      
      // Error messages suggesting JS requirement
      error.message?.includes('timeout'),
      error.message?.includes('Access denied'),
      error.message?.includes('Forbidden'),
      error.message?.includes('Low quality content detected'),
      
      // Response content suggesting bot detection
      error.response?.data?.includes('Please enable JavaScript'),
      error.response?.data?.includes('captcha'),
      error.response?.data?.includes('unusual traffic'),
      error.response?.data?.includes('robot'),
      
      // Sites known to be JS-heavy
      url.includes('twitter.com'),
      url.includes('facebook.com'),
      url.includes('instagram.com'),
      url.includes('linkedin.com'),
      url.includes('reddit.com'),
      url.includes('medium.com'),
    ];

    return indicators.some(indicator => indicator === true);
  }

  private isLowQualityContent(content: string): boolean {
    const lowQualityIndicators = [
      content.length < 100,
      content.includes('Please enable JavaScript'),
      content.includes('Access Denied'),
      content.includes('403 Forbidden'),
      content.includes('captcha'),
      content.includes('unusual traffic'),
      content.includes('robot'),
      content.trim() === '',
    ];

    return lowQualityIndicators.some(indicator => indicator === true);
  }

  private getRandomHeaders(): Record<string, string> {
    const browsers = [
      {
        'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
        'sec-ch-ua': '"Not A(Brand";v="99", "Google Chrome";v="121", "Chromium";v="121"',
        'sec-ch-ua-platform': '"Windows"',
      },
      {
        'User-Agent': 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
        'sec-ch-ua': '"Not A(Brand";v="99", "Google Chrome";v="121", "Chromium";v="121"',
        'sec-ch-ua-platform': '"macOS"',
      },
      {
        'User-Agent': 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
        'sec-ch-ua': '"Not A(Brand";v="99", "Google Chrome";v="121", "Chromium";v="121"',
        'sec-ch-ua-platform': '"Linux"',
      }
    ];

    const browser = browsers[Math.floor(Math.random() * browsers.length)];
    
    return {
      ...browser,
      'Accept': 'text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8',
      'Accept-Language': 'en-US,en;q=0.9',
      'Accept-Encoding': 'gzip, deflate, br',
      'DNT': '1',
      'Connection': 'keep-alive',
      'Upgrade-Insecure-Requests': '1',
      'Sec-Fetch-Dest': 'document',
      'Sec-Fetch-Mode': 'navigate',
      'Sec-Fetch-Site': 'none',
      'Sec-Fetch-User': '?1',
      'Cache-Control': 'max-age=0',
      'sec-ch-ua-mobile': '?0',
    };
  }

  private getRandomUserAgent(): string {
    const userAgents = [
      'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
      'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/121.0.0.0 Safari/537.36',
      'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:122.0) Gecko/20100101 Firefox/122.0',
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:122.0) Gecko/20100101 Firefox/122.0',
    ];
    
    return userAgents[Math.floor(Math.random() * userAgents.length)];
  }

  private getRandomViewport(): { width: number; height: number } {
    const viewports = [
      { width: 1920, height: 1080 },
      { width: 1366, height: 768 },
      { width: 1440, height: 900 },
      { width: 1536, height: 864 },
      { width: 1280, height: 720 },
    ];
    
    return viewports[Math.floor(Math.random() * viewports.length)];
  }

  private getRandomTimezone(): string {
    const timezones = [
      'America/New_York',
      'America/Los_Angeles',
      'America/Chicago',
      'Europe/London',
      'Europe/Berlin',
      'Asia/Tokyo',
    ];
    
    return timezones[Math.floor(Math.random() * timezones.length)];
  }

  async extractContentForResults(results: SearchResult[], targetCount: number = results.length): Promise<SearchResult[]> {
    console.log(`[EnhancedContentExtractor] Processing up to ${results.length} results to get ${targetCount} non-PDF results`);
    
    // Filter out PDF files first
    const nonPdfResults = results.filter(result => !isPdfUrl(result.url));
    const resultsToProcess = nonPdfResults.slice(0, Math.min(targetCount * 2, 10)); // Process extra to account for failures
    
    console.log(`[EnhancedContentExtractor] Processing ${resultsToProcess.length} non-PDF results concurrently`);
    
    // Process results concurrently with timeout
    const extractionPromises = resultsToProcess.map(async (result): Promise<SearchResult> => {
      try {
        // Await resource cleanup as part of completion. Racing a detached
        // timer only hid slow work while its browser contexts kept running.
        const content = await this.extractContent({
          url: result.url, 
          timeout: 6000 // Reduced timeout to 6 seconds per page
        });
        
        const cleanedContent = cleanText(content, this.maxContentLength);
        
        console.log(`[EnhancedContentExtractor] Successfully extracted: ${result.url}`);
        return {
          ...result,
          fullContent: cleanedContent,
          contentPreview: getContentPreview(cleanedContent),
          wordCount: getWordCount(cleanedContent),
          timestamp: generateTimestamp(),
          fetchStatus: 'success' as const,
        };
      } catch (error) {
        console.log(`[EnhancedContentExtractor] Failed to extract: ${result.url} - ${error instanceof Error ? error.message : 'Unknown error'}`);
        return {
          ...result,
          fullContent: '',
          contentPreview: '',
          wordCount: 0,
          timestamp: generateTimestamp(),
          fetchStatus: 'error' as const,
          error: this.getSpecificErrorMessage(error),
        };
      }
    });
    
    // Wait for all extractions to complete
    const allResults = await Promise.all(extractionPromises);
    
    // Return successful results first, up to targetCount
    const successfulResults = allResults.filter(r => r.fetchStatus === 'success');
    const failedResults = allResults.filter(r => r.fetchStatus === 'error');
    
    // Combine successful and failed results, prioritizing successful ones
    const enhancedResults = [
      ...successfulResults.slice(0, targetCount),
      ...failedResults.slice(0, Math.max(0, targetCount - successfulResults.length))
    ].slice(0, targetCount);
    
    console.log(`[EnhancedContentExtractor] Completed processing ${resultsToProcess.length} results, extracted ${successfulResults.length} successful/${failedResults.length} failed`);
    return enhancedResults;
  }

  private parseContent(html: string): string {
    const $ = cheerio.load(html);
    
    // Remove all script, style, and other non-content elements
    $('script, style, noscript, iframe, img, video, audio, canvas, svg, object, embed, applet, form, input, textarea, select, button, label, fieldset, legend, optgroup, option').remove();
    
    // Remove navigation, header, footer, and other non-content elements
    $('nav, header, footer, .nav, .header, .footer, .sidebar, .menu, .breadcrumb, aside, .ad, .advertisement, .ads, .advertisement-container, .social-share, .share-buttons, .comments, .comment-section, .related-posts, .recommendations, .newsletter-signup, .cookie-notice, .privacy-notice, .terms-notice, .disclaimer, .legal, .copyright, .meta, .metadata, .author-info, .publish-date, .tags, .categories, .navigation, .pagination, .search-box, .search-form, .login-form, .signup-form, .newsletter, .popup, .modal, .overlay, .tooltip, .toolbar, .ribbon, .banner, .promo, .sponsored, .affiliate, .tracking, .analytics, .pixel, .beacon').remove();
    
    // Remove elements with common ad/tracking classes
    $('[class*="ad"], [class*="ads"], [class*="advertisement"], [class*="tracking"], [class*="analytics"], [class*="pixel"], [class*="beacon"], [class*="sponsored"], [class*="affiliate"], [class*="promo"], [class*="banner"], [class*="popup"], [class*="modal"], [class*="overlay"], [class*="tooltip"], [class*="toolbar"], [class*="ribbon"]').remove();
    
    // Remove elements with common non-content IDs
    $('[id*="ad"], [id*="ads"], [id*="advertisement"], [id*="tracking"], [id*="analytics"], [id*="pixel"], [id*="beacon"], [id*="sponsored"], [id*="affiliate"], [id*="promo"], [id*="banner"], [id*="popup"], [id*="modal"], [id*="overlay"], [id*="tooltip"], [id*="toolbar"], [id*="ribbon"], [id*="sidebar"], [id*="navigation"], [id*="menu"], [id*="footer"], [id*="header"]').remove();
    
    // Remove image-related elements and attributes
    $('picture, source, figure, figcaption, .image, .img, .photo, .picture, .media, .gallery, .slideshow, .carousel').remove();
    $('[data-src*="image"], [data-src*="img"], [data-src*="photo"], [data-src*="picture"]').remove();
    $('[style*="background-image"]').remove();
    
    // Remove empty elements and whitespace-only elements
    $('*').each(function() {
      const $this = $(this);
      if ($this.children().length === 0 && $this.text().trim() === '') {
        $this.remove();
      }
    });
    
    // Try to find the main content area first
    let mainContent = '';
    
    // Priority selectors for main content
    const contentSelectors = [
      'article',
      'main',
      '[role="main"]',
      '.content',
      '.post-content',
      '.entry-content',
      '.article-content',
      '.story-content',
      '.news-content',
      '.main-content',
      '.page-content',
      '.text-content',
      '.body-content',
      '.copy',
      '.text',
      '.body'
    ];
    
    for (const selector of contentSelectors) {
      const $content = $(selector).first();
      if ($content.length > 0) {
        mainContent = $content.text().trim();
        if (mainContent.length > 100) { // Ensure we have substantial content
          console.log(`[EnhancedContentExtractor] Found content with selector: ${selector} (${mainContent.length} chars)`);
          break;
        }
      }
    }
    
    // If no main content found, try body content
    if (!mainContent || mainContent.length < 100) {
      console.log(`[EnhancedContentExtractor] No main content found, using body content`);
      mainContent = $('body').text().trim();
    }
    
    // Clean up the text
    const cleanedContent = this.cleanTextContent(mainContent);
    
    return cleanText(cleanedContent, this.maxContentLength);
  }
  
  private cleanTextContent(text: string): string {
    // Remove excessive whitespace
    text = text.replace(/\s+/g, ' ');
    
    // Remove image-related text and data URLs
    text = text.replace(/data:image\/[^;]+;base64,[A-Za-z0-9+/=]+/g, ''); // Remove base64 image data
    text = text.replace(/https?:\/\/[^\s]+\.(jpg|jpeg|png|gif|webp|svg|ico|bmp|tiff)(\?[^\s]*)?/gi, ''); // Remove image URLs
    text = text.replace(/\.(jpg|jpeg|png|gif|webp|svg|ico|bmp|tiff)/gi, ''); // Remove image file extensions
    text = text.replace(/image|img|photo|picture|gallery|slideshow|carousel/gi, ''); // Remove image-related words
    text = text.replace(/click to enlarge|click for full size|view larger|download image/gi, ''); // Remove image action text
    
    // Remove common non-content patterns
    text = text.replace(/cookie|privacy|terms|conditions|disclaimer|legal|copyright|all rights reserved/gi, '');
    
    // Remove excessive line breaks and spacing
    text = text.replace(/\n\s*\n/g, '\n');
    text = text.replace(/\r\n/g, '\n');
    text = text.replace(/\r/g, '\n');
    
    // Remove leading/trailing whitespace
    text = text.trim();
    
    return text;
  }

  private getSpecificErrorMessage(error: unknown): string {
    if (axios.isAxiosError(error)) {
      if (error.code === 'ECONNABORTED') {
        return 'Request timeout';
      }
      if (error.response?.status === 403) {
        return '403 Forbidden - Access denied';
      }
      if (error.response?.status === 404) {
        return '404 Not found';
      }
      if (error.message.includes('maxContentLength')) {
        return 'Content too long';
      }
      if (error.response?.status) {
        return `HTTP ${error.response.status}: ${error.message}`;
      }
      return `Network error: ${error.message}`;
    }
    
    return error instanceof Error ? error.message : 'Unknown error';
  }

  async closeAll(): Promise<void> {
    await this.browserPool.closeAll();
  }
}
