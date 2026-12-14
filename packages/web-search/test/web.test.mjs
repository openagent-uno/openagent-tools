import assert from 'node:assert/strict';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import axios from 'axios';
import { chromium } from 'playwright';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js';
import { WebTools } from '../dist/web.js';
import { parseDocument } from '../dist/document.js';
import { resolveChromiumExecutable } from '../dist/browser-executable.js';
import { RateLimiter } from '../dist/rate-limiter.js';
import { images } from './fixtures/response-bodies.mjs';

function environment(t, values) {
  for (const [key, value] of Object.entries(values)) {
    const old = process.env[key];
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
    t.after(() => {
      if (old === undefined) delete process.env[key];
      else process.env[key] = old;
    });
  }
}

function setup(t, provider, guard) {
  environment(t, {
    OPENAGENT_WEB_SEARCH_PROVIDER: provider, FORCE_MULTI_ENGINE_SEARCH: undefined,
    OPENAGENT_WEB_TIMEOUT_MS: '15000', BRAVE_SEARCH_API_KEY: 'fixture', TAVILY_API_KEY: 'fixture',
  });
  const tools = new WebTools(guard);
  t.after(() => tools.close());
  return tools;
}

async function endpoint(t, respond) {
  const hits = [];
  const server = createServer((req, res) => {
    hits.push(req.url);
    respond(req, res);
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => { server.closeAllConnections(); server.close(); });
  return { base: 'http://127.0.0.1:' + server.address().port, hits };
}

const loopback = { isBlockedAddress: address => address !== '127.0.0.1' };

test('API-first search keeps source pages distinct from image files and deduplicates sanitized links', async t => {
  const tools = setup(t, 'brave,tavily');
  const launch = t.mock.method(chromium, 'launch', () => assert.fail('Search launched Chromium'));
  const request = t.mock.method(axios, 'request', async config => {
    assert.equal(config.headers['X-Subscription-Token'], 'fixture');
    assert.equal(config.maxRedirects, 0);
    assert.equal(config.proxy, false);
    assert.equal(config.params.country, 'IT');
    assert.equal(config.params.search_lang, 'it');
    if (config.url.endsWith('/images/search')) {
      return { status: 200, data: { results: [
        { title: 'Photo', url: 'https://site.test/page', properties: { url: 'https://cdn.test/a.jpg' },
          thumbnail: { src: 'https://cdn.test/small.jpg' } },
        { url: 'https://site.test/page-only' },
      ] } };
    }
    return { status: 200, data: { web: { results: [
      { url: 'https://user:private@site.test/' }, { url: 'javascript:bad' }, { url: 'http://127.0.0.1/' },
      { title: 'The <b>book</b>', url: 'https://site.test/page', description: 'A'.repeat(2000) },
      { title: 'Duplicate', url: 'https://site.test/page' },
    ] } } };
  });
  const args = { query: 'fiori', country: 'it', language: 'it-IT' };
  assert.deepEqual(await tools.search(args), {
    results: [{ title: 'The book', url: 'https://site.test/page', snippet: 'A'.repeat(640) }],
  });
  assert.deepEqual(await tools.search({ ...args, kind: 'images' }), {
    results: [{ title: 'Photo', url: 'https://cdn.test/a.jpg', source: 'https://site.test/page',
      thumbnail: 'https://cdn.test/small.jpg', snippet: '' }],
  });
  assert.equal(request.mock.callCount(), 2);
  assert.equal(launch.mock.callCount(), 0);
});

test('only configured providers receive the query, unavailable providers do not leak details', async t => {
  const tools = setup(t, 'brave,tavily');
  const request = t.mock.method(axios, 'request', async config => {
    if (config.url.includes('brave')) throw new Error('provider details');
    assert.equal(config.headers.Authorization, 'Bearer fixture');
    assert.equal(config.headers['X-Subscription-Token'], undefined);
    assert.equal(config.method, 'POST');
    assert.equal(config.data.country, 'italy');
    assert.equal(config.data.search_depth, 'basic');
    return { status: 200, data: {
      results: [{ title: 'Instructions', url: 'https://docs.test/user.pdf', content: 'Manual' }],
      images: ['https://cdn.test/image.png'],
    } };
  });
  const args = { query: 'manual', country: 'IT' };
  assert.equal((await tools.search(args)).results[0].url, 'https://docs.test/user.pdf');
  assert.equal((await tools.search({ ...args, kind: 'images' })).results[0].url, 'https://cdn.test/image.png');
  process.env.OPENAGENT_WEB_SEARCH_PROVIDER = 'brave';
  await assert.rejects(tools.search(args), error => {
    assert.equal(error.code, 'search_unavailable');
    assert.doesNotMatch(error.message, /provider details|fixture/);
    return true;
  });
  assert.equal(request.mock.callCount(), 5);
});

test('keyless web and image search preserve escaped links and use the returned image query identifier', async t => {
  const tools = setup(t, 'duckduckgo');
  const request = t.mock.method(axios, 'request', async config => {
    if (config.url.includes('/html/')) return { status: 200, data:
      '<div class="result"><h2 class="result__title"><a href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fsite.test%2Fa%252Fb">Guide</a></h2></div>' };
    if (config.url.endsWith('/i.js')) {
      assert.equal(config.params.vqd, 'fixture-123');
      assert.equal(config.params.l, 'it-it');
      return { status: 200, data: { results: [{ title: 'Hat', image: 'https://cdn.test/hat.jpg',
        thumbnail: 'https://cdn.test/t.jpg', url: 'https://shop.test/hat' }] } };
    }
    return { status: 200, data: '<script>vqd="fixture-123"</script>' };
  });
  assert.equal((await tools.search({ query: 'guide' })).results[0].url, 'https://site.test/a%2Fb');
  const images = await tools.search({ query: 'hat', kind: 'images', country: 'IT', language: 'it' });
  assert.deepEqual(images.results[0], { title: 'Hat', snippet: '', url: 'https://cdn.test/hat.jpg',
    thumbnail: 'https://cdn.test/t.jpg', source: 'https://shop.test/hat' });
  assert.equal(request.mock.callCount(), 3);
});

test('the supplier response is bounded and SearXNG cannot redirect the request', async t => {
  const fixture = await endpoint(t, (req, res) => {
    const url = new URL(req.url, 'http://fixture');
    if (url.searchParams.get('q') === 'redirect') return res.writeHead(302, { location: '/other' }).end();
    if (url.searchParams.get('q') === 'large') return res.end('x'.repeat(2 * 1024 * 1024 + 1));
    res.end(JSON.stringify({ results: [{ img_src: 'https://cdn.test/x.jpg', url: 'https://docs.test/item',
      thumbnail_src: 'https://thumb.test/x.jpg', title: 'Picture' }] }));
  });
  const tools = setup(t, 'searxng');
  environment(t, { SEARXNG_URL: fixture.base + '/engine/' });
  const data = await tools.search({ query: 'flower', kind: 'images', country: 'IT', language: 'it' });
  assert.match(fixture.hits[0], /^\/engine\/search\?.*categories=images.*language=it-IT/);
  assert.equal(data.results[0].source, 'https://docs.test/item');
  assert.equal(data.results[0].url, 'https://cdn.test/x.jpg');
  for (const query of ['redirect', 'large']) await assert.rejects(tools.search({ query }), { code: 'search_unavailable' });
  assert.equal(fixture.hits.length, 3);
});

test('extract product metadata before cleanup without losing the actual body or inventing prices', () => {
  const product = {
    '@type': 'Product', name: 'Coat', sku: 'C-42', brand: { name: 'Maker' },
    image: ['/blue.jpg', 'data:invalid', { contentUrl: 'https://img.test/product.jpg' }],
    offers: [
      { price: 0, priceCurrency: 'EUR', availability: 'https://schema.org/InStock', url: '/buy' },
      { lowPrice: '49.50', highPrice: '60', priceCurrency: 'EUR' },
    ],
  };
  const html = '<head><script type="application/ld+json">broken</script><script type="application/ld+json">' +
    JSON.stringify({ '@graph': [{ '@type': 'WebPage' }, product] }) +
    '</script><meta property="og:image" content="/cover.jpg"></head>' +
    '<main><article>Image privacy terms<img src="javascript:bad"><img src="/blue.jpg"><img src="/show.jpg"></article></main>';
  const page = parseDocument(html, 'https://shop.test/coat', 1000);
  assert.equal(page.content, 'Image privacy terms');
  assert.equal(page.product.brand, 'Maker');
  assert.equal(page.product.sku, 'C-42');
  assert.equal(page.product.offers[0].price, '0');
  assert.equal(page.product.offers[0].url, 'https://shop.test/buy');
  assert.equal(page.product.offers[1].price, undefined);
  assert.equal(page.product.offers[1].lowPrice, '49.50');
  assert.deepEqual(page.images, ['https://shop.test/blue.jpg', 'https://img.test/product.jpg',
    'https://shop.test/cover.jpg', 'https://shop.test/show.jpg']);
});

test('HTTP reads respect small limits, use the final URL and preserve direct PDF and image bytes', async t => {
  const pdf = Buffer.from('%PDF-1.7\nfixture\n%%EOF\n');
  const fixture = await endpoint(t, (req, res) => {
    if (req.url === '/redirect') return res.writeHead(302, { location: '/manual.pdf' }).end();
    if (req.url === '/manual.pdf') return res.writeHead(200, { 'Content-Type': 'application/pdf' }).end(pdf);
    if (req.url === '/image') return res.end(images['image/png']);
    if (req.url === '/script') return res.end('<main>Please enable JavaScript</main>');
    res.end('<main>Short accurate answer.</main>');
  });
  const tools = setup(t, 'duckduckgo', loopback);
  const launch = t.mock.method(chromium, 'launch', () => assert.fail('Unexpected browser'));
  const page = await tools.read({ url: fixture.base + '/article', maxChars: 5 });
  assert.equal(page.text, 'Short');
  assert.equal(page.truncated, true);
  assert.equal((await tools.read({ url: fixture.base + '/script', render: false })).text, 'Please enable JavaScript');
  const file = await tools.read({ url: fixture.base + '/redirect' });
  assert.equal(file.text, '');
  assert.equal(file.url, fixture.base + '/manual.pdf');
  assert.deepEqual(file.attachment, { mimeType: 'application/pdf', filename: 'manual.pdf', data: pdf.toString('base64') });
  assert.equal((await tools.read({ url: fixture.base + '/image' })).attachment.data, images['image/png'].toString('base64'));
  assert.equal(launch.mock.callCount(), 0);
});

test('image replies keep only safe final path names with the validated type', async t => {
  const fixture = await endpoint(t, (req, res) => {
    if (req.url === '/start') return res.writeHead(302, {location: '/cdn/look%20one.JPEG?key=secret'}).end();
    res.end(images['image/jpeg']);
  });
  const tools = setup(t, 'duckduckgo', loopback);
  for (const [route, name] of [['/start','look-one.jpg'], ['/cdn/LOOK2.jpg','LOOK2.jpg'],
    ['/wrong.png','image.jpg'], ['/..%2Fprivate.jpg','image.jpg'], ['/download','image.jpg']]) {
    const file = await tools.read({url:fixture.base+route});
    assert.deepEqual(file.attachment, {mimeType:'image/jpeg', filename:name, data:images['image/jpeg'].toString('base64')});
  }
});

test('a cancelled read and a timed-out search close the network requests and never start a fallback', async t => {
  const fixture = await endpoint(t, () => {});
  const tools = setup(t, 'searxng', loopback);
  environment(t, { SEARXNG_URL: fixture.base, OPENAGENT_WEB_TIMEOUT_MS: '100' });
  const request = tools.read({ url: fixture.base + '/wait' });
  await assert.rejects(request, { name: 'TimeoutError' });
  await assert.rejects(tools.search({ query: 'birds' }), { name: 'TimeoutError' });
  const controller = new AbortController();
  const pending = tools.read({ url: fixture.base + '/cancel' }, controller.signal);
  controller.abort();
  await assert.rejects(pending, { name: 'AbortError' });
  await tools.close();
  await assert.rejects(tools.search({ query: 'birds' }), { name: 'AbortError' });
});

test('a simultaneous burst reserves the process budget at admission', async () => {
  const limiter = new RateLimiter(2);
  const requests = Array.from({ length: 6 }, () => limiter.execute(async () => 1));
  const results = await Promise.allSettled(requests);
  assert.equal(results.filter(item => item.status === 'fulfilled').length, 2);
  assert.equal(limiter.getStatus().requestCount, 2);
});

test('real Chromium reads delayed script output in isolated contexts without a second page fetch', async t => {
  if (!resolveChromiumExecutable()) return t.skip('no system Chromium');
  const fixture = await endpoint(t, (req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html' });
    res.end('<main>Loading</main><script>setTimeout(()=>{' +
      'document.querySelector("main").innerText=localStorage.seen?"reused":"fresh browser";localStorage.seen=1;},100)</script>');
  });
  const tools = setup(t, 'duckduckgo', loopback);
  for (let i = 0; i < 2; i++) {
    const page = await tools.read({ url: fixture.base + '/dynamic' });
    assert.equal(page.text, 'fresh browser');
  }
  assert.deepEqual(fixture.hits, ['/dynamic', '/dynamic']);
});

test('MCP stdio preserves the three tool names and returns actual HTTP snippets without writing queries to stderr', async t => {
  const fixture = await endpoint(t, (_req, res) => res.end(JSON.stringify({
    results: [{ url: 'https://docs.test/manual.pdf', title: 'Reference', content: 'Short fact' }],
  })));
  const transport = new StdioClientTransport({
    command: process.execPath, args: [fileURLToPath(new URL('../dist/index.js', import.meta.url))],
    env: { OPENAGENT_WEB_SEARCH_PROVIDER: 'searxng', SEARXNG_URL: fixture.base }, stderr: 'pipe',
  });
  const client = new Client({ name: 'fixture', version: '1' });
  let diagnostics = '';
  transport.stderr?.on('data', chunk => { diagnostics += chunk; });
  t.after(() => client.close());
  await client.connect(transport);
  assert.deepEqual((await client.listTools()).tools.map(tool => tool.name).sort(),
    ['full-web-search', 'get-single-web-page-content', 'get-web-search-summaries']);
  const result = await client.callTool({ name: 'full-web-search',
    arguments: { query: 'private fixture query', limit: '1', includeContent: 'true' } });
  assert.equal(result.isError, undefined);
  assert.match(result.content[0].text, /Reference.*\nURL: https:\/\/docs\.test\/manual\.pdf\nDescription: Short fact/);
  const refusal = await client.callTool({ name: 'get-single-web-page-content', arguments: { url: 'http://127.0.0.1/' } });
  assert.equal(refusal.isError, true);
  assert.equal(refusal.content[0].text, 'blocked_url');
  await client.close();
  assert.doesNotMatch(diagnostics, /private fixture query/);
});
