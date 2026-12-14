import { once } from 'node:events';
import { createServer, request as forwardHttp, type OutgoingHttpHeaders } from 'node:http';
import { connect, type Socket } from 'node:net';
import { resolvePublicHttpUrl, type UrlGuardOptions } from './url-guard.js';

// Playwright routes don't intercept every HTTP redirect, and Chromium can
// resolve a name again after a route check. Dial only the validated address
// for every HTTP request or HTTPS tunnel. TLS stays end-to-end in the browser.
export async function browserEgress(guard: UrlGuardOptions) {
  const clients = new Set<Socket>();
  const server = createServer();
  server.maxConnections = 128;
  server.setTimeout(30_000, socket => socket.destroy());
  server.on('connection', socket => {
    clients.add(socket);
    socket.once('close', () => clients.delete(socket));
  });

  async function target(raw: string) {
    const { url, addresses } = await resolvePublicHttpUrl(raw, guard, AbortSignal.timeout(5_000));
    const address = addresses.find(entry => entry.family === 4) ?? addresses[0];
    return { url, host: address.address };
  }

  server.on('request', async (request, response) => {
    try {
      const { url, host } = await target(request.url ?? '');
      if (response.destroyed) return;
      if (url.protocol !== 'http:') throw new Error('Invalid proxy request');
      const headers: OutgoingHttpHeaders = { ...request.headers, host: url.host };
      delete headers['proxy-authorization'];
      delete headers['proxy-connection'];
      delete headers.upgrade;
      const upstream = forwardHttp({
        host, port: Number(url.port) || 80, method: request.method, headers,
        path: url.pathname + url.search, agent: false,
      }, incoming => {
        response.writeHead(incoming.statusCode ?? 502, incoming.headers);
        incoming.on('error', () => response.destroy());
        incoming.pipe(response);
      });
      upstream.on('error', () => response.destroy());
      response.on('close', () => upstream.destroy());
      request.pipe(upstream);
    } catch {
      // Chromium may replace an empty error response with its own error
      // document, hiding the guard decision from the navigation caller.
      response.writeHead(403, { 'X-Browser-Error': 'blocked_url', 'Content-Type': 'text/plain' }).end('Blocked');
    }
  });

  server.on('connect', async (request, client, head) => {
    client.on('error', () => client.destroy());
    try {
      if (!request.url?.endsWith(':443')) throw new Error('Invalid tunnel port');
      const { url, host } = await target('https://' + request.url);
      if (client.destroyed) return;
      if (url.host + ':443' !== request.url) throw new Error('Invalid tunnel authority');
      const upstream = connect(443, host);
      upstream.setTimeout(30_000, () => upstream.destroy());
      upstream.on('error', () => client.destroy());
      client.on('close', () => upstream.destroy());
      upstream.on('close', () => client.destroy());
      upstream.once('connect', () => {
        client.write('HTTP/1.1 200 Connection Established\r\n\r\n');
        if (head.length) upstream.write(head);
        client.pipe(upstream).pipe(client);
      });
    } catch {
      client.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n');
    }
  });

  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const address = server.address();
  if (!address || typeof address === 'string') throw new Error('Browser proxy failed to bind');
  return {
    server: 'http://127.0.0.1:' + address.port,
    close() {
      server.close();
      for (const socket of clients) socket.destroy();
    },
  };
}
