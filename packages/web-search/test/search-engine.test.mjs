import assert from 'node:assert/strict';
import test from 'node:test';

import { resolveChromiumExecutable, SearchEngine, SearchUnavailableError } from '../dist/search-engine.js';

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

test('a failed search preserves distinct fixed provider causes instead of raw errors', async t => {
  const engine = new SearchEngine();
  const providerError = code => Object.assign(new Error('synthetic private provider detail'), { code });
  t.mock.method(engine, 'providers', () => new Map([
    ['one', async () => { throw providerError('ENOTFOUND'); }],
    ['two', async () => { throw new Error('synthetic wrapper', { cause: providerError('ERR_TLS_CERT_ALTNAME_INVALID') }); }],
    ['three', async () => { throw providerError('EAI_AGAIN'); }],
    ['four', async () => { throw { isAxiosError: true, response: { status: 429, data: 'synthetic token' } }; }],
  ]));
  await assert.rejects(engine.search({ query: 'example' }), error => {
    assert.ok(error instanceof SearchUnavailableError);
    assert.deepEqual(error.failures, ['dns', 'tls', 'http_throttled']);
    assert.equal(error.cause, undefined);
    assert.doesNotMatch(error.message, /synthetic/);
    return true;
  });
});

test('an unexpected successful HTTP response is a provider failure rather than an empty search', async t => {
  const { default: axios } = await import('axios');
  const provider = t.mock.method(axios, 'request', async () => ({ status: 202, data: 'synthetic private page' }));
  const engine = new SearchEngine();
  t.mock.method(engine, 'providers', () => new Map([['one', query => engine.tryDuckDuckGoSearch(query)]]));
  await assert.rejects(engine.search({ query: 'example' }), error => {
    assert.ok(error instanceof SearchUnavailableError);
    assert.deepEqual(error.failures, ['http_unexpected']);
    return true;
  });
  assert.equal(provider.mock.callCount(), 1);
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

function siteEngine(t) {
  const env = { provider: process.env.OPENAGENT_WEB_SEARCH_PROVIDER, force: process.env.FORCE_MULTI_ENGINE_SEARCH };
  process.env.OPENAGENT_WEB_SEARCH_PROVIDER = 'browser-bing,browser-brave,duckduckgo';
  delete process.env.FORCE_MULTI_ENGINE_SEARCH;
  t.after(() => {
    for (const [name, value] of [['OPENAGENT_WEB_SEARCH_PROVIDER', env.provider], ['FORCE_MULTI_ENGINE_SEARCH', env.force]]) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  });
  const engine = new SearchEngine();
  engine.searchHtml = async () => assert.fail('unexpected browser');
  engine.tryDuckDuckGoSearch = async () => assert.fail('unexpected HTTP provider');
  return engine;
}

test('an explicit site restriction checks the destination before selecting a provider', async t => {
  const engine = siteEngine(t);
  const calls = [];
  engine.tryBrowserBingSearch = async () => {
    calls.push('bing');
    return ['https://notexample.org/', 'https://example.org.evil.test/', 'https://unrelated.test/example.org',
      'https://example.org@unrelated.test/', 'https://example.org:secret@unrelated.test/', 'bad URL']
      .map(url => ({ ...hit, url, title: 'Official example.org' }));
  };
  engine.tryBrowserBraveSearch = async () => {
    calls.push('brave');
    return ['https://other.example/', 'https://journal.example.org/article', 'https://example.org/index']
      .map(url => ({ ...hit, url }));
  };
  const result = await engine.search({ query: '2026 annual review SITE:Example.Org', numResults: 2 });
  assert.deepEqual(calls, ['bing', 'brave']);
  assert.deepEqual(result.results.map(r => r.url), ['https://journal.example.org/article', 'https://example.org/index']);
  assert.equal(result.engine, 'Browser Brave');
});

test('Bing rows beyond the requested limit survive URL decoding and local site filtering', async t => {
  const engine = siteEngine(t);
  const query = 'annual update site:example.org';
  const urls = ['https://calendar.example/', 'https://reference.example/', 'https://example.org/news', 'https://example.org/older'];
  const requests = [];
  engine.searchHtml = async (base, options) => {
    requests.push([base, options.query]);
    return urls.map(url => '<li class="b_algo"><h2><a href="https://www.bing.com/ck/a?u=a1' +
      Buffer.from(url).toString('base64url') + '">Article</a></h2></li>').join('');
  };
  const result = await engine.search({ query, numResults: 1 });
  assert.deepEqual(requests, [['https://www.bing.com/search', query]]);
  assert.deepEqual(result.results.map(r => r.url), ['https://example.org/news']);
});

test('empty scoped results stay empty across providers, including forced comparison', async t => {
  const engine = siteEngine(t);
  const calls = [];
  engine.tryBrowserBingSearch = async () => { calls.push('bing'); return [hit]; };
  engine.tryBrowserBraveSearch = async () => { calls.push('brave'); return [hit]; };
  engine.tryDuckDuckGoSearch = async () => { calls.push('ddg'); return [hit]; };
  const query = 'site:example.org "annual update"';
  assert.deepEqual((await engine.search({ query })).results, []);
  assert.deepEqual(calls, ['bing', 'brave', 'ddg']);
  process.env.FORCE_MULTI_ENGINE_SEARCH = 'true';
  engine.tryBrowserBingSearch = async () => [hit, hit, hit];
  engine.tryDuckDuckGoSearch = async () => [{ ...hit, url: 'https://example.org/news' }];
  assert.equal((await engine.search({ query })).engine, 'duckduckgo');
});

test('no local narrowing of images, ordinary queries or ambiguous site expressions', async t => {
  const engine = siteEngine(t);
  engine.tryBrowserBingSearch = engine.tryDuckDuckGoSearch = async ({ numResults }) => {
    assert.equal(numResults, 1);
    return [hit];
  };
  for (const query of ['news', '-site:other.test news', 'site:other.test OR news', 'news | site:other.test',
    'site:other.test -site:excluded.test', 'site:one.test site:two.test', 'NOT site:other.test',
    '"site:other.test"', '(site:other.test)', 'site:https://other.test', 'site:other.test/news',
    'site:*.other.test', 'site:other..test', 'site:other.test:8080', 'site:other.test@fake.test',
    'site:localhost', 'website:other.test', 'site:127.0.0.1']) {
    assert.deepEqual((await engine.search({ query, numResults: 1 })).results, [hit], query);
  }
  assert.deepEqual((await engine.search({ query: 'site:other.test', kind: 'images', numResults: 1 })).results, [hit]);
});

test('explicit international and nested sites match only their canonical domain tree', async t => {
  const engine = siteEngine(t);
  engine.tryBrowserBingSearch = async () => ['https://xn--bcher-kva.example/', 'https://shop.xn--bcher-kva.example./',
    'https://en.shop.xn--bcher-kva.example/'].map(url => ({ ...hit, url }));
  const result = await engine.search({ query: 'site:shop.bücher.example/ books' });
  assert.deepEqual(result.results.map(r => r.url), ['https://shop.xn--bcher-kva.example./', 'https://en.shop.xn--bcher-kva.example/']);
});
