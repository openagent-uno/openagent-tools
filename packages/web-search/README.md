# Web Search MCP

Brave results use the primary result heading and link. When Brave displays a
redirect wrapper, the tool uses the public destination shown in the result's
citation. A truncated path falls back to the destination origin.

Hosts can import `fetchPublicPage` from `openagent-web-search-mcp/dist/url-guard.js`
to retrieve public HTTP responses. Pass Axios request options for response
format, size and time limits. The guard controls DNS, redirects and proxy settings.

Independent MCP server. Install the published package, provision Chromium explicitly with `npm run install-browser` when using browser-backed engines, then run `openagent-web-search-mcp`. Package installation does not download browsers or start listeners.

Browser-backed search and page extraction share the same Chromium executable resolver: `OPENAGENT_CHROME_BINARY`, then `CHROME_PATH`, then a supported system Chrome/Chromium installation, then Playwright's managed Chromium. The pool defaults to Chromium. Use `BROWSER_TYPES=chromium` for an explicitly Chromium-only runtime; additional engines run only when configured and separately provisioned. Firefox/WebKit never receive the Chrome executable path. Installations do not download browsers automatically.

Page extraction only fetches `http` and `https` URLs whose host resolves exclusively to public unicast addresses. Loopback, private (RFC 1918), carrier-grade NAT/Tailscale (`100.64.0.0/10`), link-local and cloud-metadata (`169.254.0.0/16`), unique-local IPv6 and IPv4-embedding IPv6 forms of those ranges are refused with `BlockedUrlError`. Every redirect hop is validated before it is requested, in both the HTTP client and the browser fallback; the HTTP client's sockets connect only to the addresses that were checked, and it connects directly rather than through `HTTP(S)_PROXY`. A refused URL is never retried in the browser.

Browser extraction runs at most two isolated contexts concurrently per extractor.
Every request releases its context on success, refusal, navigation failure and
HTTP fallback failure. Concurrent requests share one in-flight launch per browser
type, and pool shutdown drains those launches before closing their browsers.
Batch extraction awaits each operation and its cleanup instead of reporting a
timeout while leaving browser work running in the background. HTTP and navigation
operations retain their own configured timeouts; this is not an eight-second
deadline for an entire batch. See [resource lifecycle](https://github.com/openagent-uno/openagent-tools/blob/main/docs/web-search-browser-resources.md).

## Page title metadata

Version `1.0.0-beta.4` returns the HTML document title in
`get-single-web-page-content`, from the same guarded HTTP response or rendered
DOM as the body. Entity decoding and whitespace normalization apply; titles
are bounded to 1,024 characters. A missing/blank title is explicitly unavailable,
not inferred from the URL or a heading. `EnhancedContentExtractor.extractPage`
returns `{content, title}` with `title: null` when absent; the existing
`extractContent` API still returns only a string. Public-address/redirect guards,
browser limits and owned context cleanup remain unchanged.

`test/page-content.test.mjs` exercises a local reserved-domains HTML fixture,
one-fetch metadata/body consistency, legacy text/truncation, entities, absent
titles, rendered metadata and blocked-address refusal. Source tests do not
qualify a receiving host or an agent's final answer.

## Release 1.0.0-beta.5

The published package uses Zod 4 and updated transitive dependencies. The
web-search and extraction tool schemas retain the existing input contract.

## Image responses (1.0.0-beta.6)

`get-single-web-page-content` now decides what a response is from its bytes.
The HTTP body is read as bytes from the same guarded fetch used for pages —
public-address pre-check, pinned DNS lookup and per-hop redirect validation —
and is never fetched a second time.

| Response body | Tool result |
| --- | --- |
| JPEG, PNG, GIF or WebP magic, within the image limits | A text block (`Image from`, `MIME Type`, `Size`) followed by an MCP image block: `{type: "image", data: <base64>, mimeType}` |
| Supported image above `MAX_IMAGE_BYTES` | `UnsupportedContentError`, code `image_too_large` |
| Supported image with a side above `MAX_IMAGE_SIDE` or an area above `MAX_IMAGE_PIXELS` | `UnsupportedContentError`, code `image_dimensions_exceeded` |
| Supported magic whose header has no readable, non-zero dimensions | `UnsupportedContentError`, code `image_malformed` |
| Other binary: a non-textual `Content-Type` (for example `application/pdf`, `image/avif`), or NUL bytes in the first 4,096 bytes | `UnsupportedContentError`, code `unsupported_binary` |
| Any body above `MAX_RESPONSE_BYTES` | `ResponseTooLargeError`, code `response_too_large` |
| Textual (`text/*`, HTML, XML, JSON, JavaScript or no `Content-Type`) | Unchanged title and text extraction |

The image `mimeType` comes from the magic bytes, not from the `Content-Type`
header, and `data` is the exact response bytes; images are not decoded,
resized or re-encoded. Width and height are read from the image header as
the file declares them. `maxContentLength` applies to extracted text only.
SVG is textual and is handled as a document, not as an image.

| Setting | Default | Bounds |
| --- | --- | --- |
| `MAX_RESPONSE_BYTES` | 15,728,640 (15 MiB) | Bytes buffered from one HTTP response of any type; raised to `MAX_IMAGE_BYTES` when that is larger |
| `MAX_IMAGE_BYTES` | 5,242,880 (5 MiB) | Bytes of a returned image |
| `MAX_IMAGE_SIDE` | 16,384 | Pixels of the longer side |
| `MAX_IMAGE_PIXELS` | 33,554,432 | Width × height |

`UnsupportedContentError` (`name`, `code`, `url`, `contentType`) and
`ResponseTooLargeError` (`name`, `code`, `url`, `limit`) are final in the
same way as `BlockedUrlError` (`code: "blocked_url"`): they are not retried
in the browser, and binary is never decoded as text. The browser fallback
for bot-detection and script-rendered HTML is unchanged and returns text only.

`EnhancedContentExtractor.extractPage` returns `{content: "", title: null,
image: {data, mimeType, bytes, width, height}}` for an image. The string-only
`extractContent` API, and therefore `full-web-search`, cannot carry an image:
it throws `UnsupportedContentError` (code `image_without_text`), which
the extractor records as an error. The MCP tool returns text and renders a
**Content Extraction Failed** message for an included error result.

### Bounded transport

`fetchPublicPage` (`dist/url-guard.js`), the one guarded fetch behind page
extraction and `readPublicMedia`, caps every response body while it is read,
before it is buffered: at the caller's `maxContentLength` in bytes, otherwise
at `DEFAULT_MAX_RESPONSE_BYTES` (15 MiB). The count is taken after content
decoding, so it holds without a `Content-Length` and for a compressed body
that expands. The read is aborted at the ceiling and reported as
`ResponseTooLargeError`; a streaming `responseType` is refused. Fifteen
mebibytes is far above ordinary HTML and comparable to the point at which
large crawlers stop reading a document; a page above it is refused, not
truncated.

### Reusable media reader: `readPublicMedia`

A host that needs the image behind a public URL imports the compiled helper
instead of writing its own fetch, MIME sniffing and dimension reader:

```js
import { readPublicMedia } from 'openagent-web-search-mcp/dist/public-media.js';

const media = await readPublicMedia(url, {
  timeout: 15000,            // cumulative HTTP deadline in milliseconds
  maxImageBytes: 5242880,
  maxImageSide: 16384,
  maxImagePixels: 33554432,
  userAgent: 'host-a/1.0',
});
```

Every option is optional and defaults to the value shown, except `userAgent`,
which defaults to the package name. The HTTP deadline applies across requests
and redirects. DNS validation before each request is awaited separately.
`maxResponseBytes` additionally sets the transport ceiling (default: the larger of 15 MiB and `maxImageBytes`). A limit
that is not a positive integer throws `RangeError` before anything is
requested.

| Outcome | Result |
| --- | --- |
| JPEG, PNG, GIF or WebP within every limit | `{mimeType, data, bytes, width, height}`; `data` is base64 of the exact response bytes |
| Ordinary page content (a textual body) | `null` |
| Non-public, non-http(s) or unparseable URL, on any hop | `BlockedUrlError`, `code: "blocked_url"` |
| Body above the transport ceiling | `ResponseTooLargeError`, `code: "response_too_large"` |
| Image over a limit, malformed image, other binary | `UnsupportedContentError` with the `code` from the table above |
| Network failure, timeout, HTTP 4xx/5xx | The HTTP client's error, unchanged |

The helper performs one `fetchPublicPage` call and types the body with
`classifyResponseBody`, the same function and the same limits check that
`get-single-web-page-content` uses; there is no second validation path. The
module imports only the URL guard, so loading it starts neither the MCP
server nor a browser. It also exports `readImageDimensions(bytes)`,
`sniffImageMimeType(bytes)`, `classifyResponseBody`, `UnsupportedContentError`
and the `DEFAULT_MAX_IMAGE_*` constants; the names published from
`dist/page-content.js` in this version remain available there.

`test/public-media.test.mjs` covers, on a loopback server with synthetic
bodies: all four formats with measurements, `null` for pages, the default
guard refusing loopback, link-local, IPv6 loopback, `file:` and invalid URLs
before any request, a redirect to a non-public address, the byte limit at
and one byte over, the side and area limits at and one pixel over, malformed
headers, invalid limits, the transport ceiling at and one byte over with a
declared length, chunked and gzip bodies, the default ceiling on an endless
body, and page extraction refusing an oversized page without reaching the
browser while normal HTML still extracts.

`test/response-mime.test.mjs` serves `test/fixtures/response-bodies.mjs` from
a loopback server: the JPEG regression, all four formats under correct,
generic, wrong and absent declared types, redirects, a redirect to a
non-public address, the byte limit, unsupported and mislabelled binary, the
legacy API, and unchanged HTML (charset parameter, BOM, undeclared type,
non-ASCII text) and browser fallback. No external network is used.
