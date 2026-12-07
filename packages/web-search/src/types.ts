export interface SearchResult {
  title: string;
  url: string;
  description: string;
  fullContent: string;
  contentPreview: string;
  wordCount: number;
  timestamp: string;
  fetchStatus: 'success' | 'error' | 'timeout';
  error?: string;
}

export interface SearchResponse {
  query: string;
  limit: number;
  results: SearchResult[];
  totalFound: number;
  searchTimestamp: string;
  processingTimeMs: number;
}

export interface SearchOptions {
  query: string;
  numResults?: number;
  timeout?: number;
}

/** A raster image response, identified by its magic bytes and bounded in bytes and pixels. */
export interface PageImage {
  /** Base64 of the exact response bytes. */
  data: string;
  mimeType: 'image/jpeg' | 'image/png' | 'image/gif' | 'image/webp';
  bytes: number;
  /** Pixel dimensions declared by the image header. */
  width: number;
  height: number;
}

export interface ExtractedPage {
  /** Extracted text; empty when the response is an image. */
  content: string;
  /** HTML document title, or null when the source has no non-empty title. */
  title: string | null;
  /** Present only when the guarded HTTP response was a supported raster image. */
  image?: PageImage;
}

export interface ContentExtractionOptions {
  url: string;
  timeout?: number;
  maxContentLength?: number;
}

export interface WebSearchToolInput {
  query: string;
  limit?: number;
  includeContent?: boolean;
  maxContentLength?: number;
}

export interface WebSearchToolOutput {
  results: SearchResult[];
  total_results: number;
  search_time_ms: number;
  query: string;
  status?: string;
}

// New types for search summaries (snippets only)
export interface SearchSummaryResult {
  title: string;
  url: string;
  description: string;
  timestamp: string;
}

export interface SearchSummaryOutput {
  results: SearchSummaryResult[];
  total_results: number;
  search_time_ms: number;
  query: string;
}

// New types for single page content
export interface SinglePageContentOutput {
  url: string;
  title: string;
  content: string;
  contentPreview: string;
  wordCount: number;
  timestamp: string;
  fetchStatus: 'success' | 'error';
  error?: string;
}

// Search result with metadata about which search engine was used
export interface SearchResultWithMetadata {
  results: SearchResult[];
  engine: string;
}
