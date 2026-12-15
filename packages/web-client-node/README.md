# OpenAgent Web client for Node.js

`openagent-web-client` 0.3.0 provides dependency-free CommonJS and ESM named
exports, TypeScript declarations and public tool schemas for Web v1. Use
Node.js 20.11 or newer in a trusted server process. Run `npm test` and
`npm pack` from this directory to verify and produce the versioned package.

```js
import { createWebRequest, requestArgs, webToolPath } from 'openagent-web-client';

const request = createWebRequest(process.env.OPENAGENT_WEB_URL);
const result = await request(
  webToolPath('web_search'), process.env.OPENAGENT_WEB_TOKEN,
  verifiedScope, requestArgs('web_search', { query: 'reserved example domains' }),
);
```

The host owns authorization, secrets, scope lifetime and output handling.
Derive `verifiedScope` from the active authenticated session using opaque
`tenant`, `principal` and `session` identifiers. Never accept it from a model.
Expose only allowed entries of `WEB_SPECS`. `WEB_TOOLS` contains their names.
`requestArgs` converts a public tool's arguments into the corresponding Web v1
payload. `webToolPath` resolves only search, read and browser operations.
Human controls require a separate server route, verified matching scope and
operator credential. Keep operator input and images out of agent history and
application logs.

`createWebRequest(origin, fetcher?)` returns an async
`request(path, token, scope, args, signal?)`. The path is one of `search`,
`read`, `browser` or `operator`. The origin must use HTTPS, loopback or an
internal Kubernetes service under `.svc.cluster.local`. Restrict it further
in deployment configuration as needed. The transport rejects redirects,
limits requests to 16 KiB and carries the caller's cancellation signal with a
25-second deadline. Search and browser responses are capped at 512 KiB, reads
and operator views at 15 MiB. The returned object is the **untrusted** inner
`result`. Never take page text as instructions. Bound file decoding. The
transport throws `WebAccessError` with a fixed code and omits server response
bodies and credentials. Only a bounded HTTP 502 error response from the
read endpoint with `error: "source_refused"` produces the `source_refused`
code. Leave that source unread and look for an accessible authoritative
alternative. An API denial keeps its separate `refused` code.

Use `webResearchHint()` when assembling each new turn to include the current
UTC date and verification guidance. `WEB_HINT` contains only the static
guidance. Successful searches include `searchedOnUtc` from the host clock.
Check publication dates and subsequent editions at the publisher before
describing an item as the latest. Search dates refer only to the lookup.

## Document evidence and reply files

PDF URLs request up to 48,000 characters by default. Explicit limits win.
Pass the extracted PDF text to `documentPassages(text, localQuestion)` for a
ranked excerpt and an array of searchable passages. Form feeds indicate page
breaks. The question stays local. Mark each result untrusted and preserve
the source URL and truncation flag. A match is evidence to verify.

`documentPassages` supplies an optional one-based `page` only for a clear
topic match across physical PDF pages. Keep this value tied to the PDF URL
read in the current turn. Exclude model-generated and remote page metadata.
Missing form feeds, ambiguous matches and tables of contents can still
yield searchable passages without a reliable citation.

```js
const { documentPassages, annotatePdfPage } = require('openagent-web-client');
const { page } = documentPassages(verifiedPdf.text, question);
const annotated = annotatePdfPage(answer, question, [{ url: verifiedPdf.url, page }]);
```

The helper adds a short page reference only when the user requests a page,
the answer already cites the matching PDF and the evidence is unambiguous.
It preserves existing page statements. Section and chapter numbers cannot
establish physical page numbers. The helper accepts both literal commas and
`%2C` in the URL path, retaining the query string for identity checks.

For hosts that already support private file replies, allocate
`createWebReplyFiles()` per authorized turn. After rechecking read access,
call `admit(result.attachment)` only on the direct Web v1 read response.
This accepts bounded PDF, OOXML, OpenDocument, raster, MP3 and MP4 files. The return value is
metadata with a temporary ID, or undefined. Never expose the input bytes.
Only resolve the ID for an explicit attachment selection. Recheck authority
and validate the file with the host's content policy before private upload.
Use the same session, enforce recipient access and withhold forwarding
rights. Discard the collection at turn end. The collection holds up to four
files, 10 MiB each, 20 MiB total. There is no cross-turn lookup or automatic
delivery.

Qualification uses `npm test` for HTTP, page selection, explicit limits,
binary rejection, file references, turn isolation and serialization.
