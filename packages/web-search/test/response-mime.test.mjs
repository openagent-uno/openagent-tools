import assert from 'node:assert/strict';
import test from 'node:test';
import { createServer } from 'node:http';
import { EnhancedContentExtractor } from '../dist/enhanced-content-extractor.js';
import { UnsupportedContentError, classifyResponseBody, pageContentBlocks, sniffImageMimeType } from '../dist/page-content.js';
import { BlockedUrlError } from '../dist/url-guard.js';
import { htmlPage, images, unsupportedBinary } from './fixtures/response-bodies.mjs';

/** Local server: each path maps to [contentType, body] or a redirect target. */
async function serve(t, routes) {
  const hits = [];
  const server = createServer((req, res) => {
    hits.push(req.url);
    const route = routes[req.url];
    if (!route) { res.writeHead(404); res.end(); return; }
    if (typeof route === 'string') { res.writeHead(302, { Location: route }); res.end(); return; }
    const [contentType, body] = route;
    res.writeHead(200, contentType ? { 'Content-Type': contentType } : {});
    res.end(body);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  return { base: `http://127.0.0.1:${server.address().port}`, hits };
}

function extractor(t, noBrowser = true) {
  const instance = new EnhancedContentExtractor({ isBlockedAddress: address => address !== '127.0.0.1' });
  if (noBrowser) instance.extractPageWithBrowser = async () => { throw new Error('browser fallback must not run'); };
  t.after(() => instance.closeAll());
  return instance;
}

test('a public image/jpeg response becomes MCP image content, not text decoded from binary', async t => {
  const jpeg = images['image/jpeg'];
  const site = await serve(t, { '/photo.jpg': ['image/jpeg', jpeg] });
  const url = `${site.base}/photo.jpg`;
  const page = await extractor(t).extractPage({ url });

  assert.deepEqual(page, { content: '', title: null, image: { data: jpeg.toString('base64'), mimeType: 'image/jpeg', bytes: jpeg.length, width: 1, height: 1 } });
  const blocks = pageContentBlocks(url, page);
  assert.equal(blocks.length, 2);
  assert.equal(blocks[0].type, 'text');
  assert.ok(blocks[0].text.includes(url) && blocks[0].text.includes('image/jpeg') && blocks[0].text.includes(`${jpeg.length} bytes`));
  assert.ok(!blocks[0].text.includes('�'), 'no replacement characters');
  assert.deepEqual(blocks[1], { type: 'image', data: jpeg.toString('base64'), mimeType: 'image/jpeg' });
  assert.ok(Buffer.from(blocks[1].data, 'base64').equals(jpeg), 'bytes survive unchanged');
  assert.deepEqual(site.hits, ['/photo.jpg'], 'exactly one fetch');
});

test('every supported raster format is identified by magic, whatever the declared type', async t => {
  for (const [mimeType, bytes] of Object.entries(images)) {
    assert.equal(sniffImageMimeType(bytes), mimeType);
    for (const declared of [mimeType, 'application/octet-stream', 'text/html', undefined]) {
      const body = classifyResponseBody('https://public.example/a', bytes, declared);
      assert.equal(body.image.mimeType, mimeType);
      assert.equal(body.image.data, bytes.toString('base64'));
    }
  }
  assert.equal(sniffImageMimeType(Buffer.from('RIFF\0\0\0\0WAVEfmt ')), null);
  assert.equal(sniffImageMimeType(Buffer.from([0xff, 0xd8])), null);
  assert.equal(sniffImageMimeType(Buffer.alloc(0)), null);
});

test('an image behind a redirect is returned from the validated final hop', async t => {
  const site = await serve(t, { '/latest': '/files/pixel.png', '/files/pixel.png': ['image/png', images['image/png']] });
  const page = await extractor(t).extractPage({ url: `${site.base}/latest` });
  assert.equal(page.image.mimeType, 'image/png');
  assert.deepEqual(site.hits, ['/latest', '/files/pixel.png']);
});

test('an image redirect to a non-public address is refused, with no image and no browser fallback', async t => {
  const site = await serve(t, { '/reddit.com/photo.jpg': 'http://169.254.169.254/photo.jpg' });
  await assert.rejects(extractor(t).extractPage({ url: `${site.base}/reddit.com/photo.jpg` }), BlockedUrlError);
});

test('an image above the byte limit is a typed error, not a truncated or text result', async t => {
  const oversized = Buffer.concat([images['image/png'], Buffer.alloc(64)]);
  assert.throws(() => classifyResponseBody('https://public.example/big.png', oversized, 'image/png', oversized.length - 1),
    error => error instanceof UnsupportedContentError && /above the \d+-byte limit/.test(error.message));
  assert.ok(classifyResponseBody('https://public.example/big.png', oversized, 'image/png', oversized.length).image);
});

test('unsupported binary is a typed error and never reaches the browser fallback', async t => {
  const site = await serve(t, {
    '/reddit.com/doc.pdf': ['application/pdf', unsupportedBinary],
    '/mislabelled': ['text/html', unsupportedBinary],
    '/fake.jpg': ['image/jpeg', 'plain words, not image bytes'],
  });
  for (const path of ['/reddit.com/doc.pdf', '/mislabelled', '/fake.jpg']) {
    await assert.rejects(extractor(t).extractPage({ url: `${site.base}${path}` }), error => {
      assert.ok(error instanceof UnsupportedContentError, path);
      assert.equal(error.url, `${site.base}${path}`);
      assert.ok(!error.message.includes('�'));
      return true;
    });
  }
});

test('legacy extractContent reports an image as unsupported instead of returning binary or empty text', async t => {
  const site = await serve(t, { '/pixel.gif': ['image/gif', images['image/gif']] });
  await assert.rejects(extractor(t).extractContent({ url: `${site.base}/pixel.gif` }),
    error => error instanceof UnsupportedContentError && error.contentType === 'image/gif');
});

test('HTML, charset parameters, a BOM and an undeclared type still extract text and title', async t => {
  const site = await serve(t, {
    '/page': ['text/html; charset=utf-8', htmlPage],
    '/bom': ['text/html', Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from(htmlPage)])],
    '/undeclared': [null, htmlPage],
    '/accented': ['application/xhtml+xml', htmlPage.replace('Certain', 'Café – certain')],
  });
  for (const path of ['/page', '/bom', '/undeclared', '/accented']) {
    const page = await extractor(t).extractPage({ url: `${site.base}${path}` });
    assert.equal(page.image, undefined, path);
    assert.equal(page.title, 'Reserved Domains', path);
    assert.ok(page.content.includes('Example domains remain available'), path);
    const blocks = pageContentBlocks(`${site.base}${path}`, page);
    assert.equal(blocks.length, 1);
    assert.match(blocks[0].text, /\*\*Title:\*\* Reserved Domains\n/);
  }
  const accented = await extractor(t).extractContent({ url: `${site.base}/accented` });
  assert.ok(accented.includes('Café – certain'));
});

test('browser fallback still runs for low-quality HTML and keeps its text result', async t => {
  const site = await serve(t, { '/app': ['text/html', '<html><body><p>Please enable JavaScript</p></body></html>'] });
  const instance = extractor(t, false);
  let fallback = 0;
  instance.extractPageWithBrowser = async () => { fallback++; return { content: 'rendered text', title: 'Rendered' }; };
  assert.deepEqual(await instance.extractPage({ url: `${site.base}/app` }), { content: 'rendered text', title: 'Rendered' });
  assert.equal(fallback, 1);
});
