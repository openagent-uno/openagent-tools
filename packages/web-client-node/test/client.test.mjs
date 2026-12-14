import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import test from 'node:test';
import {
  createWebRequest, requestArgs, webToolPath, webOrigin, isWebToken,
  WEB_SPECS, WEB_TOOLS, WebAccessError, readBoundedText, WEB_HINT, webResearchHint,
} from '../index.js';

const scope = { tenant: 'tenant-1', principal: 'member-1', session: 'conversation-1' };
const token = randomBytes(24).toString('hex');

test('CJS and ESM use one public catalog, operator controls stay separate', () => {
  assert.equal(createRequire(import.meta.url)('..').WEB_SPECS, WEB_SPECS);
  assert.deepEqual([...WEB_TOOLS].map(webToolPath), ['search', 'search', 'read', 'browser']);
  assert.deepEqual(requestArgs('web_images', { query: 'trees' }), { query: 'trees', kind: 'images', limit: 5 });
  for (const action of ['resume', 'screenshot']) {
    assert.throws(() => requestArgs('web_browser', { action }), WebAccessError);
  }
  assert.throws(() => webToolPath('operator'), WebAccessError);
  assert.throws(() => requestArgs('web_search', { query: 'trees', principal: 'other' }), WebAccessError);
});

test('origin and credential validation reject ambiguous service configuration', () => {
  for (const origin of ['https://web.example', 'http://localhost', 'http://[::1]:8080',
    'http://127.0.0.1:8080', 'http://web.example.svc.cluster.local:4202']) {
    assert.equal(webOrigin(origin + '/'), origin);
  }
  for (const origin of ['https://abc@web.example', 'https://web.example/?', 'https://web.example/path',
    'http://external.example', 'http://bad.svc.cluster.local.example', 'ftp://web.example', null]) {
    assert.equal(webOrigin(origin), null);
  }
  assert.ok(isWebToken(token));
  assert.ok(!isWebToken(token + ' '));
  assert.ok(!isWebToken('short'));
});

test('real HTTP POST carries server scope, unwraps results and refuses redirects', async t => {
  const paths = [];
  const server = createServer(async (req, res) => {
    paths.push(req.url);
    let body = '';
    for await (const chunk of req) body += chunk;
    assert.ok(req.headers.authorization === 'Bearer ' + token);
    assert.equal(req.method, 'POST');
    assert.deepEqual(JSON.parse(body), { ...scope, args: { query: 'trees' } });
    if (req.url === '/v1/search') return res.end(JSON.stringify({ result: { results: [], searchedOnUtc: '1990-01-01' }, untrusted: true }));
    res.writeHead(307, { location: '/unsafe' }).end();
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => { server.closeAllConnections(); server.close(); });
  const request = createWebRequest('http://127.0.0.1:' + server.address().port);
  const args = { query: 'trees' };
  const before = new Date().toISOString().slice(0, 10);
  const found = await request('search', token, { ...scope, extra: 'ignored' }, args);
  assert.deepEqual(found.results, []);
  assert.ok([before, new Date().toISOString().slice(0, 10)].includes(found.searchedOnUtc));
  assert.ok(webResearchHint().includes(new Date().toISOString().slice(0, 10)));
  assert.match(WEB_HINT, /latest edition/);
  assert.match(WEB_HINT, /chapter numbers are not page numbers/);
  await assert.rejects(request('read', token, scope, args), { code: 'unavailable' });
  await assert.rejects(request('browser', token, { ...scope, session: '' }, args), { code: 'invalid-args' });
  await assert.rejects(request('operator', token, scope, { value: 'a'.repeat(16384) }), { code: 'invalid-args' });
  await assert.rejects(request('../unsafe', token, scope, args), { code: 'invalid-args' });
  assert.deepEqual(paths, ['/v1/search', '/v1/read']);
});

test('errors are bounded and redact response bodies, aborted calls never start', async () => {
  for (const [status, code] of [[400, 'invalid-args'], [403, 'refused'], [409, 'conflict'], [429, 'limited'], [504, 'unavailable']]) {
    const req = createWebRequest('https://web.example', async () => new Response('private', { status }));
    await assert.rejects(req('operator', token, scope, {}), e => e.code === code && !e.message.includes('private'));
  }
  const req = createWebRequest('https://web.example', async () => Response.json({ result: { text: 'a'.repeat(524288) } }));
  await assert.rejects(req('browser', token, scope, {}), { code: 'unavailable' });
  assert.equal((await req('read', token, scope, {})).text.length, 524288);
  assert.deepEqual(await readBoundedText(new Response('hello'), 'utf-8', 4), { text: 'hell', truncated: true });
  const stopped = createWebRequest('https://web.example', () => assert.fail('dispatched aborted call'));
  await assert.rejects(stopped('search', token, scope, {}, AbortSignal.abort()), { name: 'AbortError' });
});

test('only a bounded read refusal identifies an origin refusal, with no body disclosure or retry', async () => {
  const refusal = JSON.stringify({ error: 'source_refused', detail: 'private' });
  for (const [path, status, body, code] of [
    ['read', 502, refusal, 'source_refused'], ['read', 502, '{}', 'unavailable'],
    ['browser', 502, refusal, 'unavailable'], ['search', 502, refusal, 'unavailable'],
    ['read', 403, refusal, 'refused'], ['read', 502, 'not JSON', 'unavailable'],
    ['read', 502, refusal + ' '.repeat(1024), 'unavailable'],
  ]) {
    let count = 0;
    const request = createWebRequest('https://web.example', async () => {
      count++;
      return new Response(body, { status });
    });
    await assert.rejects(request(path, token, scope, {}), error =>
      error instanceof WebAccessError && error.code === code && !error.message.includes('private'));
    assert.equal(count, 1);
  }
});
