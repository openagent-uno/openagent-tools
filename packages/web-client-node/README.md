# OpenAgent Web client for Node.js

`openagent-web-client` 0.1.0 provides dependency-free CommonJS and ESM named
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
