import assert from 'node:assert/strict';
import test from 'node:test';

import { resolveChromiumExecutable, SearchEngine } from '../dist/search-engine.js';

const hit = {
  title: 'Relevant result',
  url: 'https://example.test/result',
  description: 'A useful answer from the first engine.',
  timestamp: '2026-09-01T00:00:00.000Z',
};

test('Brave citations recover destinations behind wrapped result links', () => {
  const engine = new SearchEngine();
  const results = engine.parseBraveResults(`
    <div data-type="web">
      <a href="/go/v1#wrapped">
        <cite class="snippet-url">https://example.org <span>› docs › getting-started</span></cite>
        <div class="search-snippet-title">Getting started</div>
      </a>
      <a href="https://example.net/related">Related link</a>
      <p class="snippet-content">Introduction to the documentation.</p>
    </div>
    <div data-type="web">
      <a href="/go/v1#wrapped">
        <cite class="snippet-url">https://www.example.net <span>› articles › …</span></cite>
        <div class="search-snippet-title">Public articles</div>
      </a>
    </div>
    <div class="result"><h2><a href="https://example.com/direct">Direct link</a></h2></div>
  `, 5);
  assert.deepEqual(results.map(({ title, url }) => [title, url]), [
    ['Getting started', 'https://example.org/docs/getting-started'],
    ['Public articles', 'https://www.example.net/'],
    ['Direct link', 'https://example.com/direct'],
  ]);
  assert.equal(results[0].description, 'Introduction to the documentation.');
});

test('later empty or failed engines cannot erase earlier search results', async () => {
  const previousForce = process.env.FORCE_MULTI_ENGINE_SEARCH;
  const previousQuality = process.env.ENABLE_RELEVANCE_CHECKING;
  process.env.FORCE_MULTI_ENGINE_SEARCH = 'true';
  process.env.ENABLE_RELEVANCE_CHECKING = 'false';

  const engine = new SearchEngine();
  engine.tryBrowserBingSearch = async () => [hit];
  engine.tryBrowserBraveSearch = async () => {
    throw new Error('browser unavailable');
  };
  engine.tryDuckDuckGoSearch = async () => [];
  engine.handleBrowserError = async () => {};

  try {
    const result = await engine.search({ query: 'specific long-tail query', numResults: 5 });
    assert.equal(result.engine, 'Browser Bing');
    assert.deepEqual(result.results, [hit]);
  } finally {
    if (previousForce === undefined) delete process.env.FORCE_MULTI_ENGINE_SEARCH;
    else process.env.FORCE_MULTI_ENGINE_SEARCH = previousForce;
    if (previousQuality === undefined) delete process.env.ENABLE_RELEVANCE_CHECKING;
    else process.env.ENABLE_RELEVANCE_CHECKING = previousQuality;
  }
});

test('Chromium resolution prefers operator config and falls back to system Chrome', () => {
  const present = new Set([
    '/opt/openagent/chrome',
    '/usr/bin/google-chrome',
  ]);
  const exists = (candidate) => present.has(candidate);

  assert.equal(
    resolveChromiumExecutable(
      { OPENAGENT_CHROME_BINARY: '/opt/openagent/chrome' },
      'linux',
      exists,
    ),
    '/opt/openagent/chrome',
  );
  assert.equal(
    resolveChromiumExecutable({}, 'linux', exists),
    '/usr/bin/google-chrome',
  );
  assert.equal(
    resolveChromiumExecutable({}, 'linux', () => false),
    undefined,
  );
});

test('Bing tracking envelopes resolve to validated source URLs only', async () => {
  const engine = new SearchEngine();
  const destinations = ['https://example.org/title', 'https://127.0.0.1/', 'javascript:alert(1)'];
  engine.searchHtml = async () => destinations.map(url =>
    '<li class="b_algo"><h2><a href="https://www.bing.com/ck/a?!&amp;u=a1' + Buffer.from(url).toString('base64url') + '">link</a></h2></li>').join('');
  const results = await engine.tryBrowserBingSearch({ numResults: 5 });
  assert.deepEqual(results.map(r => r.url), [destinations[0]]);
});

test('one retry for a transient lookup only within the original deadline', async t => {
  const {default:axios} = await import('axios');
  const engine = new SearchEngine();
  const query = { query:'example', numResults:3, signal:AbortSignal.timeout(3000) };
  let calls = 0, status = 503;
  t.mock.method(axios, 'request', async () => {
    if (++calls === 1) throw {isAxiosError:true,response:{status}};
    return {status:200,data:'<div class="no-results">none</div>'};
  });
  assert.deepEqual(await engine.tryDuckDuckGoSearch(query), []);
  assert.equal(calls, 2);
  for (status of [401,403,429]) {
    calls = 0;
    await assert.rejects(engine.tryDuckDuckGoSearch(query));
    assert.equal(calls, 1);
  }
  status = 502; calls = 0;
  await assert.rejects(engine.tryDuckDuckGoSearch({...query,signal:AbortSignal.timeout(15)}));
  assert.equal(calls, 1);
});

test('file names preserve meaningful segments without accepting paths or control codes', async () => {
  const {documentFilename} = await import('../dist/document.js');
  const file = path => documentFilename('https://example.org/' + path, 'pdf');
  assert.equal(file('Guide%2C%20%C3%A9t%C3%A9.pdf?a=b'), 'Guide-ete.pdf');
  for (const bad of ['bad%2Fpath.pdf','CON.pdf','%00x.pdf','x.pdf.exe','%ef.pdf','ab%E2%80%AE.pdf']) assert.equal(file(bad),'document.pdf');
});
