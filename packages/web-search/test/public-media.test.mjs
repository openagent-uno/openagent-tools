import assert from 'node:assert/strict';
import test from 'node:test';
import { createServer } from 'node:http';
import { gzipSync } from 'node:zlib';
import { EnhancedContentExtractor } from '../dist/enhanced-content-extractor.js';
import { UnsupportedContentError, classifyResponseBody, readImageDimensions, readPublicMedia } from '../dist/public-media.js';
import { BlockedUrlError, DEFAULT_MAX_RESPONSE_BYTES, ResponseTooLargeError, fetchPublicPage } from '../dist/url-guard.js';
import { htmlPage, images, pngHeader, unsupportedBinary } from './fixtures/response-bodies.mjs';

// Loopback stands in for a public host; every other address keeps its real classification.
const loopbackOnly = { isBlockedAddress: address => address !== '127.0.0.1' };

/** Local server: each path maps to [headers, body], a redirect target, or a handler. */
async function serve(t, routes) {
  const hits = [];
  const server = createServer((req, res) => {
    hits.push(req.url);
    const route = routes[req.url];
    if (!route) { res.writeHead(404); res.end(); return; }
    if (typeof route === 'string') { res.writeHead(302, { Location: route }); res.end(); return; }
    if (typeof route === 'function') { route(res); return; }
    res.writeHead(200, route[0]);
    res.end(route[1]);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  return { base: `http://127.0.0.1:${server.address().port}`, hits };
}

const rejectsWith = (promise, type, code) => assert.rejects(promise, error => {
  assert.ok(error instanceof type, `${error?.name}: ${error?.message}`);
  assert.equal(error.code, code);
  return true;
});

test('readPublicMedia returns MIME, base64 and measurements for each raster format, from one fetch', async t => {
  const routes = Object.fromEntries(Object.entries(images).map(([mimeType, bytes]) => [`/${mimeType}`, [{ 'Content-Type': 'application/octet-stream' }, bytes]]));
  const site = await serve(t, routes);
  for (const [mimeType, bytes] of Object.entries(images)) {
    assert.deepEqual(await readPublicMedia(`${site.base}/${mimeType}`, {}, loopbackOnly),
      { data: bytes.toString('base64'), mimeType, bytes: bytes.length, width: 1, height: 1 });
  }
  assert.equal(site.hits.length, Object.keys(images).length);
});

test('readPublicMedia sends the caller User-Agent and follows a redirect to the validated final hop', async t => {
  let userAgent;
  const site = await serve(t, {
    '/latest': '/pixel.png',
    '/pixel.png': res => { userAgent = res.req.headers['user-agent']; res.writeHead(200, { 'Content-Type': 'image/png' }); res.end(images['image/png']); },
  });
  const media = await readPublicMedia(`${site.base}/latest`, { userAgent: 'host-a/1.0', timeout: 5000 }, loopbackOnly);
  assert.equal(media.mimeType, 'image/png');
  assert.equal(userAgent, 'host-a/1.0');
  assert.deepEqual(site.hits, ['/latest', '/pixel.png']);
});

test('readPublicMedia returns null for ordinary page content', async t => {
  const site = await serve(t, {
    '/page': [{ 'Content-Type': 'text/html; charset=utf-8' }, htmlPage],
    '/undeclared': [{}, htmlPage],
    '/data.json': [{ 'Content-Type': 'application/json' }, '{"a":1}'],
  });
  for (const path of ['/page', '/undeclared', '/data.json']) {
    assert.equal(await readPublicMedia(`${site.base}${path}`, {}, loopbackOnly), null, path);
  }
});

test('the SSRF guard is active by default: a non-public URL is refused before any request', async t => {
  const site = await serve(t, { '/pixel.png': [{ 'Content-Type': 'image/png' }, images['image/png']] });
  await rejectsWith(readPublicMedia(`${site.base}/pixel.png`), BlockedUrlError, 'blocked_url');
  await rejectsWith(readPublicMedia('http://169.254.169.254/pixel.png'), BlockedUrlError, 'blocked_url');
  await rejectsWith(readPublicMedia('http://[::1]/pixel.png'), BlockedUrlError, 'blocked_url');
  await rejectsWith(readPublicMedia('file:///tmp/pixel.png'), BlockedUrlError, 'blocked_url');
  await rejectsWith(readPublicMedia('not a url'), BlockedUrlError, 'blocked_url');
  assert.deepEqual(site.hits, [], 'nothing was requested');
});

test('a redirect to a non-public address is refused and returns no image', async t => {
  const site = await serve(t, { '/latest': 'http://169.254.169.254/pixel.png' });
  await rejectsWith(readPublicMedia(`${site.base}/latest`, {}, loopbackOnly), BlockedUrlError, 'blocked_url');
  assert.deepEqual(site.hits, ['/latest']);
});

test('the image byte limit is exact: at the limit is accepted, one byte over is refused', async t => {
  const png = images['image/png'];
  const site = await serve(t, { '/pixel.png': [{ 'Content-Type': 'image/png' }, png] });
  const url = `${site.base}/pixel.png`;
  assert.equal((await readPublicMedia(url, { maxImageBytes: png.length }, loopbackOnly)).bytes, png.length);
  await rejectsWith(readPublicMedia(url, { maxImageBytes: png.length - 1 }, loopbackOnly), UnsupportedContentError, 'image_too_large');
});

test('the side and area limits are exact, and are the same check for readPublicMedia and classification', async t => {
  const wide = pngHeader(64, 32);
  const site = await serve(t, { '/wide.png': [{ 'Content-Type': 'image/png' }, wide] });
  const url = `${site.base}/wide.png`;
  const read = options => readPublicMedia(url, options, loopbackOnly);

  assert.deepEqual(readImageDimensions(wide), { width: 64, height: 32 });
  const atLimit = await read({ maxImageSide: 64, maxImagePixels: 2048 });
  assert.equal(atLimit.width, 64);
  assert.equal(atLimit.height, 32);
  await rejectsWith(read({ maxImageSide: 63 }), UnsupportedContentError, 'image_dimensions_exceeded');
  await rejectsWith(read({ maxImagePixels: 2047 }), UnsupportedContentError, 'image_dimensions_exceeded');

  // The height counts as a side too, and the defaults bound an unconfigured read.
  const classify = (bytes, limits) => () => classifyResponseBody('https://public.example/a.png', bytes, 'image/png', limits);
  const coded = code => error => error instanceof UnsupportedContentError && error.code === code;
  assert.throws(classify(pngHeader(32, 64), { maxImageSide: 63 }), coded('image_dimensions_exceeded'));
  assert.ok(classify(pngHeader(16384, 2048))().image);
  assert.throws(classify(pngHeader(16385, 1)), coded('image_dimensions_exceeded'));
  assert.throws(classify(pngHeader(16384, 2049)), coded('image_dimensions_exceeded'));
});

test('an image whose header carries no usable dimensions is malformed, not returned', async t => {
  const site = await serve(t, {
    '/truncated.png': [{ 'Content-Type': 'image/png' }, images['image/png'].subarray(0, 16)],
    '/empty.png': [{ 'Content-Type': 'image/png' }, pngHeader(0, 10)],
    '/headless.jpg': [{ 'Content-Type': 'image/jpeg' }, Buffer.from([0xff, 0xd8, 0xff, 0xd9])],
    '/doc.pdf': [{ 'Content-Type': 'application/pdf' }, unsupportedBinary],
  });
  for (const path of ['/truncated.png', '/empty.png', '/headless.jpg']) {
    await rejectsWith(readPublicMedia(`${site.base}${path}`, {}, loopbackOnly), UnsupportedContentError, 'image_malformed');
  }
  await rejectsWith(readPublicMedia(`${site.base}/doc.pdf`, {}, loopbackOnly), UnsupportedContentError, 'unsupported_binary');
  assert.equal(readImageDimensions(Buffer.from(htmlPage)), null);
});

test('a limit that is not a positive integer is rejected instead of disabling the check', async () => {
  for (const options of [{ maxImageBytes: 0 }, { maxImageSide: -1 }, { maxImagePixels: NaN }, { maxResponseBytes: Infinity }, { timeout: 1.5 }]) {
    await assert.rejects(readPublicMedia('https://public.example/a.png', options, { resolve: async () => { throw new Error('no lookup expected'); } }), RangeError);
  }
});

test('the transport ceiling is exact and holds without a Content-Length and after decompression', async t => {
  const body = Buffer.alloc(4096, 'a');
  const site = await serve(t, {
    '/declared': [{ 'Content-Type': 'text/html' }, body],
    '/chunked': res => { res.writeHead(200, { 'Content-Type': 'text/html' }); res.write(body.subarray(0, 1000)); res.end(body.subarray(1000)); },
    '/compressed': [{ 'Content-Type': 'text/html', 'Content-Encoding': 'gzip' }, gzipSync(body)],
  });
  assert.ok(gzipSync(body).length < 100, 'the compressed body is well under the ceiling on the wire');
  for (const path of ['/declared', '/chunked', '/compressed']) {
    const url = `${site.base}${path}`;
    assert.equal(await readPublicMedia(url, { maxResponseBytes: 4096 }, loopbackOnly), null, path);
    await assert.rejects(readPublicMedia(url, { maxResponseBytes: 4095 }, loopbackOnly), error => {
      assert.ok(error instanceof ResponseTooLargeError, `${path}: ${error?.message}`);
      assert.deepEqual([error.code, error.url, error.limit], ['response_too_large', url, 4095]);
      return true;
    });
  }
});

test('fetchPublicPage is bounded when the caller sets no limit, and never streams a body through', async t => {
  let sent = 0;
  const site = await serve(t, {
    '/endless': res => {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      const chunk = Buffer.alloc(1024 * 1024, 'a');
      const pump = () => { if (res.destroyed) return; sent += chunk.length; res.write(chunk, pump); };
      res.on('error', () => {});
      pump();
    },
  });
  await rejectsWith(fetchPublicPage(`${site.base}/endless`, {}, loopbackOnly), ResponseTooLargeError, 'response_too_large');
  assert.ok(sent <= DEFAULT_MAX_RESPONSE_BYTES + 8 * 1024 * 1024, `read stopped near the ceiling, after ${sent} bytes`);
  await assert.rejects(fetchPublicPage(`${site.base}/endless`, { responseType: 'stream' }, loopbackOnly), TypeError);
});

test('page extraction keeps the ceiling final: no browser fallback, and normal HTML still extracts', async t => {
  const saved = { MAX_RESPONSE_BYTES: process.env.MAX_RESPONSE_BYTES, MAX_IMAGE_BYTES: process.env.MAX_IMAGE_BYTES, MAX_IMAGE_SIDE: process.env.MAX_IMAGE_SIDE };
  Object.assign(process.env, { MAX_RESPONSE_BYTES: '4096', MAX_IMAGE_BYTES: '4096', MAX_IMAGE_SIDE: '63' });
  t.after(() => {
    for (const [name, value] of Object.entries(saved)) {
      if (value === undefined) delete process.env[name]; else process.env[name] = value;
    }
  });
  const padded = (bytes) => htmlPage.replace('</main>', `<!--${'a'.repeat(bytes - Buffer.byteLength(htmlPage) - 7)}--></main>`);
  const site = await serve(t, {
    // A path the fallback heuristics would otherwise send to the browser.
    '/twitter.com/big': [{ 'Content-Type': 'text/html' }, padded(4097)],
    '/twitter.com/fits': [{ 'Content-Type': 'text/html' }, padded(4096)],
    '/twitter.com/wide.png': [{ 'Content-Type': 'image/png' }, pngHeader(64, 32)],
    '/page': [{ 'Content-Type': 'text/html' }, htmlPage],
  });
  const instance = new EnhancedContentExtractor(loopbackOnly);
  let fallback = 0;
  instance.extractPageWithBrowser = async () => { fallback++; return { content: 'rendered text', title: 'Rendered' }; };
  t.after(() => instance.closeAll());

  assert.equal(Buffer.byteLength(padded(4097)), 4097);
  await rejectsWith(instance.extractPage({ url: `${site.base}/twitter.com/big` }), ResponseTooLargeError, 'response_too_large');
  await rejectsWith(instance.extractContent({ url: `${site.base}/twitter.com/big` }), ResponseTooLargeError, 'response_too_large');
  await rejectsWith(instance.extractPage({ url: `${site.base}/twitter.com/wide.png` }), UnsupportedContentError, 'image_dimensions_exceeded');
  assert.equal(fallback, 0, 'a size failure never reaches the browser');

  for (const path of ['/twitter.com/fits', '/page']) {
    const page = await instance.extractPage({ url: `${site.base}${path}` });
    assert.equal(page.title, 'Reserved Domains', path);
    assert.ok(page.content.includes('Example domains remain available'), path);
  }
  assert.equal(fallback, 0);
});
