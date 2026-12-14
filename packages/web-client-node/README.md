# OpenAgent Web client for Node.js

`openagent-web-client` 0.2.0 provides dependency-free CommonJS and ESM named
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
bodies and credentials. Never blindly retry interactive actions.

## Document evidence and reply files

PDF URLs request up to 48,000 characters by default. Explicit limits win.
Pass the extracted PDF text to `documentPassages(text, localQuestion)` for a
ranked excerpt and an array of searchable passages. Form feeds indicate page
breaks. The question stays local. Mark each result untrusted and preserve
the source URL and truncation flag. A match is evidence to verify.

For hosts that already support private file replies, allocate
`createWebReplyFiles()` per authorized turn. After rechecking read access,
call `admit(result.attachment)` only on the direct Web v1 read response.
This accepts bounded PDF, OOXML and raster files. The return value is
metadata with a temporary ID, or undefined. Never expose the input bytes.
Only resolve the ID for an explicit attachment selection. Recheck authority
and validate the file with the host's content policy before private upload.
Use the same session, enforce recipient access and withhold forwarding
rights. Discard the collection at turn end. The collection holds up to four
files, 10 MiB each, 20 MiB total. There is no cross-turn lookup or automatic
delivery.

Qualification uses `npm test` for HTTP, page selection, explicit limits,
binary rejection, file references, turn isolation and serialization.
