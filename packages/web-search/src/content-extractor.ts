import { EnhancedContentExtractor } from './enhanced-content-extractor.js';
import type { ContentExtractionOptions, SearchResult } from './types.js';
import type { UrlGuardOptions } from './url-guard.js';

/** Compatibility entry point for callers that only want HTTP text. */
export class ContentExtractor {
  private readonly reader: EnhancedContentExtractor;

  constructor(urlGuard: UrlGuardOptions = {}) {
    this.reader = new EnhancedContentExtractor(urlGuard);
  }

  async extractContent(options: ContentExtractionOptions): Promise<string> {
    return this.reader.extractContent({ ...options, render: false });
  }

  async extractContentForResults(results: SearchResult[], targetCount = results.length): Promise<SearchResult[]> {
    return this.reader.extractContentForResults(results, targetCount, { render: false });
  }
}
