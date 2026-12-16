# Private Web v1

Run this service once for multiple trusted hosts. Public clients and model
prompts never receive service credentials. The service performs public search,
content retrieval and optional browser actions. The embedding application
retains identity, consent, session membership and the decision to expose a tool.

## Running

Build with `npm ci && npm run build` or build the Dockerfile in this directory.
Set `OPENAGENT_WEB_CLIENTS_FILE` to the path of a private JSON array and start
`node dist/serve.js`. Each entry contains an `app` identifier, a unique random
`token` of 32–256 printable ASCII characters, an `access` role and optional
positive integer `perMinute` and `perUser` limits. Generate at least 32 random
bytes per token and encode as base64url. Never use examples as credentials.
Rotate by replacing the mounted file and restarting the service. Multiple
entries with the same app and role share budgets. The default bind is
127.0.0.1:4202. Set `OPENAGENT_WEB_HOST` and `OPENAGENT_WEB_PORT` as needed.
Use an authenticated private network with transport encryption across hosts.
There is no public ingress, persistent profile or externally routable debugging port.

| Role | Permitted paths |
| --- | --- |
| read | POST /v1/search and /v1/read |
| browse | Read paths and POST /v1/browser |
| operator | POST /v1/operator on an existing session for the same app |
| monitor | GET /v1/metrics for counters by app, route, status, elapsed milliseconds, searches and cache hits |

Only GET /healthz is public. It reports process availability. Qualify the
providers and browser separately using a real search, a public page and an
open/read/close cycle. Install Chromium with its sandbox, the system PDF text
utility and an isolated temporary directory. Use a non-root UID with no extra
capabilities. Restrict egress to public web addresses and the trusted resolver.
Check for a working sandbox inside the actual pod. See [browser controls](interactive.md).

The monitor counts successful searches with no results under
`/v1/search/results/empty` for each app. Failures returned as 502
increment `/failure/<category>` on the relevant route. Categories include
`dns`, `tls`, `transport`, `timeout`, `http_refused`, `http_throttled`,
`http_client`, `http_server`, `http_unexpected` and `other`. A failed search
counts each category once even when multiple providers encounter it. The `timeout`
category covers an upstream attempt. Status 504 records an exceeded operation
or service deadline.
Counters contain no queries, URLs, credentials, request configuration,
or upstream error messages.

## Host contract

Authenticate with HTTP Bearer authorization. Send JSON with the exact keys
`tenant`, `principal`, `session`, `args`. The first three are opaque identifiers
(1–192 letters, digits, period, hyphen, colon or underscore) derived on the
server from the current authorization. Recheck access before and after I/O.
Only the contents of `args` come from a tool. Responses use
`{"result":{…},"untrusted":true}` on success or a short `error` code.
Treat snippets, titles, forms, links, documents and pixels as untrusted data.
Keep personal data out of searches. Never replay a browser action on a timeout.

| Tool | Path | Arguments |
| --- | --- | --- |
| web_search | /v1/search | query up to 512 characters, kind web, optional language, country and limit up to 10 |
| web_images | /v1/search | Same with kind images and limit up to 50 |
| web_fetch | /v1/read | url, optional maxChars up to 48000 and render flag. False forces HTTP only |
| web_browser | /v1/browser | [Actions with current page references](interactive.md) |
| Human only | /v1/operator | Existing session actions including takeover, screenshot and explicit resume. Open is forbidden |

In 1.0.0-beta.9, `kind: web` with a single positive `site:example.org`
restriction filters each provider's results by destination hostname,
including subdomains. A provider that returns only unrelated pages no
longer suppresses later providers. A successful lookup with no matching
destinations can return an empty list. Complex site operators and image
queries retain the provider's interpretation.

Read may return product fields, source images, text and an attachment.
The attachment contains a verified MIME type and base64 data. PDF text covers
at most 32 pages. Office transport accepts DOCX, XLSX, PPTX, ODT, ODS and ODP
containers with a matching type or an appropriate extension on a generic
binary response. Office text extraction uses a bounded subprocess with Python 3.
If extraction fails, the original attachment is still returned.
Direct MP3 and MP4 reads return an attachment and no extracted transcript.
The reader checks the declared MIME type (or extension for generic binary
responses), bounded MPEG Layer III frames or an MP4 video track and payload.
It never plays, transcodes or follows media references. This is structural
validation. Playback depends on the client's codec support. The default and
maximum size is 10 MiB. Set `MAX_AUDIO_VIDEO_BYTES` to lower the limit.
Treat attachments as private even when the source is public.
Keep binary bodies, credentials and operator data out of model history.
`MAX_PDF_BYTES` defaults to 5 MiB and `MAX_OFFICE_BYTES` to 10 MiB.
See [provider selection and public URL checks](../README.md).

## Operational limits

The server accepts 16 KiB requests and at most 15 MiB serialized responses.
Per app and role, admission defaults to 300 calls per minute and 20 per user.
`OPENAGENT_WEB_CONCURRENCY` defaults to 12 active operations. The service
deadline is 18 seconds. A timeout returns 504, saturation 503, a rate limit 429,
an unavailable provider 502, a blocked destination 403 and a browser conflict
409. Only successful nonempty public search results up to 64 KiB enter the
30-second in-memory cache. Keys include app, tenant, user and normalized
query parameters. It holds at most 128 entries. Never cache pages, operator
commands or browser state. Browser sessions and budgets are process-local.
Use a single replica until session affinity and external admission are available.

The [Node adapter](../../web-client-node/) and [Python catalog adapter](../../web-client-python/)
use this API. Applications can continue using the MCP stdio server independently.

In beta.8 a denied upstream read (401, 403 or 451) returns HTTP 502 with
the public error code `source_refused`. No response body or authentication
detail crosses the service boundary. A client can try another public
source. A blocked URL still fails locally with 403. The public HTML search
provider retries a transient GET once inside its deadline. Search result
links use validated destinations when the provider wraps them. Download
names are derived from a single safe path segment and the verified format.

Direct raster images carry a portable filename in beta.10. A matching
basename comes from the final URL path, never its query. JPEG names use
the .jpg extension. Unsafe or mismatched names fall back to image and
the extension of the byte-validated format. The image bytes do not change.
