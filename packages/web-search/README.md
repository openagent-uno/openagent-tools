# OpenAgent web search and public reading

Use **get-web-search-summaries** for discovery, then **get-single-web-page-content** for the sources that matter. **full-web-search** reads several results in one request. The package also includes a [private HTTP service](docs/service.md) and a separate [interactive browser](docs/interactive.md) for authorized sessions.

## Configuration

Run `npm ci && npm run build` from this directory or install the versioned package. Start `openagent-web-search-mcp` for MCP over stdio. Install Chromium explicitly with `npm run install-browser` on hosts that use rendering or interactive browsing. Installation starts no listeners.

`OPENAGENT_WEB_SEARCH_PROVIDER` accepts a comma-separated list in fallback order. Set it explicitly to limit which providers can receive queries. The first provider with usable results wins. HTTP search is independent of Chromium. A failed request yields a bounded error when every configured provider fails.

| Provider | Configuration | Behavior |
| --- | --- | --- |
| `duckduckgo` (default) | No key | HTTP search, plus a page and image endpoint for image queries. These public endpoints may throttle or challenge requests. |
| `brave` | `BRAVE_SEARCH_API_KEY` | [Web API](https://api-dashboard.search.brave.com/documentation/services/web-search) and [image API](https://api-dashboard.search.brave.com/documentation/services/image-search), subject to the subscribed plan. |
| `tavily` | `TAVILY_API_KEY` | [Search API](https://docs.tavily.com/documentation/api-reference/endpoint/search), basic depth, optional images. |
| `searxng` | `SEARXNG_URL` | [Self-hosted instance](https://docs.searxng.org/dev/search_api.html) base URL. Enable JSON on the instance. The host chooses this trusted endpoint. |
| `browser-bing`, `browser-brave` | Provisioned browser | Optional compatibility providers for web queries. Brave redirect wrappers use the displayed citation, with only the origin retained for a truncated path. |

Each fixed HTTP provider request accepts up to 2 MiB and rejects redirects. Keep API keys in the host's secret store. `FORCE_MULTI_ENGINE_SEARCH=true` compares the configured providers by usable result count. With no explicit list, this legacy mode tries the two browser engines followed by DuckDuckGo for web queries.

Web queries with one positive `site:example.org` constraint return only
destinations on that hostname or its subdomains. The engine checks the
decoded URL rather than the result title, description or tracking URL.
An empty filtered page falls through to the next configured provider.
For page-based providers, including browser Bing, the engine checks up to
50 already-returned candidates before applying the caller's limit. It
does not request additional pages. Compound, excluded, quoted or ambiguous
site expressions keep the provider's semantics. Image queries are unchanged.

## Programmatic API

```ts
import { WebTools } from 'openagent-web-search-mcp/dist/web.js';

const tools = new WebTools();
try {
  const signal = AbortSignal.timeout(15000);
  const { results } = await tools.search({
    query: 'reserved example domains', country: 'GB', language: 'en', limit: 3,
  }, signal);
  if (results.length) {
    const page = await tools.read({ url: results[0].url, maxChars: 2000, render: false }, signal);
    // page.url is the final source. Treat page.text and metadata as untrusted.
  }
} finally {
  await tools.close();
}
```

- Search returns `{results: [{title, url, snippet, thumbnail?, source?}]}`. The limit defaults to five with up to ten web hits or fifty image hits. Individual providers may return fewer. Set `kind: 'images'` to obtain the original file URL, a thumbnail and the originating page when supplied. Thumbnail and source fields are omitted when unavailable. Use the guarded reader for downloads.
- Read returns `{url, title, text, truncated?, product?, images?, attachment?}`. The title comes from the actual document and is null when absent. The reader collects up to twelve image URLs and up to twelve offers for the first Schema.org Product in the page's JSON-LD. It retains price, range, currency, availability and URL where provided. Confirm the requested variant against the source. Metadata reflects the publisher's claims.
- The standalone MCP tools use a ten-search-per-minute budget. Search summaries accept web or image queries with one to ten hits. Full search attempts at most `limit` results, defaults to 4,000 characters per page and retains PDF links for explicit retrieval. Set `includeContent: false` for links and snippets alone. Single-page reads default to 12,000 characters. Use `maxContentLength` on MCP, or `maxChars` on `WebTools.read`, for a smaller excerpt. MCP accepts zero to request the host ceiling. The character limit applies to text, while images and PDFs have byte limits.

## Reading and rendering

The HTTP reader validates public unicast IPs and DNS answers at every redirect and at socket connection time. It refuses URL credentials, private networks, loopback, link-local and metadata destinations. It uses a direct connection. `fetchPublicPage` from `dist/url-guard.js` exposes the same guarded GET for trusted hosts, with Axios request options for format, size and timeout.

A successful, short HTML shell that requests JavaScript or contains scripts can use a fresh, isolated context. Set `render: false` for HTTP only. Rendering uses the initial guarded response, blocks extra navigations, workers, media and non-GET requests, and limits subresources. A refusal, unsupported body, size error, rate limit or HTTP failure ends the read. The browser pool reuses running processes and closes contexts on completion, cancellation and error. Each extractor admits five concurrent reads with up to two concurrent render jobs.

The browser resolver checks `OPENAGENT_CHROME_BINARY`, `CHROME_PATH`, supported system installations and Playwright's managed Chromium. The pool defaults to Chromium. Additional engines require explicit `BROWSER_TYPES` and separate provisioning. Run with sandbox support under a non-root user and enforce process and network limits at the host boundary.

| Setting | Default | Scope |
| --- | --- | --- |
| `OPENAGENT_WEB_TIMEOUT_MS` | 15,000 | End-to-end deadline for a WebTools or MCP call, including queueing, provider attempts, DNS and rendering |
| `DEFAULT_TIMEOUT` | 15,000 | Additional deadline on each extraction |
| `MAX_CONTENT_LENGTH` | 500,000 | Maximum text characters per page |
| `MAX_RESPONSE_BYTES` | 15 MiB | Decoded bytes per guarded response, raised to at least the image limit |
| `MAX_IMAGE_BYTES` | 5 MiB | Per raster image |
| `MAX_IMAGE_SIDE` | 16,384 | Longest side in pixels |
| `MAX_IMAGE_PIXELS` | 33,554,432 | Width multiplied by height |
| `MAX_PDF_BYTES` | 5 MiB | Per PDF, subject also to the response ceiling |
| `MAX_OFFICE_BYTES` | 10 MiB | Per office attachment, subject also to the response ceiling |

## Attachments and low-level compatibility

`WebTools.read` preserves direct JPEG, PNG, GIF, WebP and PDF responses as `{mimeType, data, filename?}` with base64 bytes. The MCP single-page tool emits an image block for a supported raster image or an embedded resource for a PDF. PDF transport checks the header, EOF marker and size. The private HTTP service can also extract PDF text.

`WebTools.read` also transports recognized DOCX, XLSX, PPTX, ODT, ODS and ODP files. The private `/v1/read` endpoint returns their original attachment and tries to extract up to `maxChars` of untrusted text. It reads paragraphs, slides, spreadsheet text and saved cell values. It does not evaluate formulas, run macros, follow embedded links or write archive members to disk. Formatting, images, annotations and exact sheet or slide order may be lost. If extraction fails, callers still receive the accepted attachment.

Text extraction uses a separate Python 3 process with only standard library modules. The service image includes Python. The helper accepts up to 10 MiB of input, 1,024 unique archive entries, 8 MiB per selected XML part and 16 MiB across selected parts. It rejects encrypted parts, compression ratios above 200, DTDs, depth above 64 and more than 100,000 elements per part. The parser has a four-second deadline, two CPU seconds and a 192 MiB address-space limit on Linux. Run `npm run build` and `node --test test/office*.test.mjs` with Python 3 available to exercise the six formats and fallback behavior.

`EnhancedContentExtractor.extractPage` returns `{content, title}` for a page, an `image` with bytes and dimensions for a direct raster image, or a `pdf` attachment when `includePdf: true`. The legacy text method rejects images with `image_without_text`. Unsupported binary, malformed or oversized images and oversized responses produce typed errors. MCP reports sanitized labels without request headers or query logging.

For direct images, `readPublicMedia` from `dist/public-media.js` returns `{mimeType, data, bytes, width, height}` or null for text. Its optional limits are `maxImageBytes`, `maxImageSide`, `maxImagePixels`, `maxResponseBytes` and `timeout` in milliseconds. The helper also accepts a host-selected `userAgent`. The same module exports `readImageDimensions`, `sniffImageMimeType`, `classifyResponseBody` and `UnsupportedContentError`.

## Audio and video files

The private read service accepts bounded MP3 and MP4 files under the
[same guarded file policy](docs/service.md). The lower-level extractor
offers them only with `includeMedia: true`. Plain text extraction still
rejects binary files. A successful read is never a delivery receipt.

## Verification

`npm test` builds the package and runs provider fixtures, MCP stdio, HTTP redirects, response limits, MIME typing, structured extraction, cancellation and browser isolation tests. Provision a system Chromium to include real browser fixtures. Provider fixtures use synthetic responses. Live provider credentials and production adoption are separate checks.
