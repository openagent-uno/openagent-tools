import assert from 'node:assert/strict';
import test from 'node:test';
import { binary, browser, pages } from './test-fixture.mjs';

const ref = (text, label) => text.split('\n').filter((line) => line.includes(label)).map((line) => line.match(/\[(\w+_\d+)\]/)?.[1]).find(Boolean);

test('a compact view carries values and nearby text, short refs and no secrets', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/': `<title>Invoice</title><h1>Invoice 1042</h1><p>Customer: Example Ltd</p><p>Total due: 250 EUR</p>
      <label>Reference <input value="PO-77"></label><label>Card <input autocomplete="cc-number" value="4111111111111111"></label>
      <label>Password <input type="password" value="hunter2"></label><label>Code <input autocomplete="one-time-code" value="998877"></label>
      <label>Status <select><option>Draft</option><option selected>Sent</option><option>Paid</option></select></label>
      <label><input type="checkbox" checked> Send a copy</label><textarea aria-label="Notes">Call before delivery</textarea>
      <table><tr><th>Item</th><th>Qty</th></tr><tr><td>Chair</td><td>4</td></tr></table>
      <div role="alert">Payment overdue</div><button disabled>Archive</button><div style="cursor:pointer" onclick="1">Open menu</div>
      <nav><a href="/a">Orders</a> <a href="/b">Clients</a></nav><p>${'word '.repeat(100)}</p><p>See <a href="/c">the terms</a> first.</p>
      <p style="display:none">Hidden text</p><button aria-hidden="true">Decorative</button>`,
  });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const view = await page.ok('read_page', { tabId, filter: 'compact' });
  for (const expected of [/heading "Invoice 1042"/, /Customer: Example Ltd/, /Total due: 250 EUR/, /"Reference" = "PO-77"/, /"Status".*"Sent".*Draft/,
    /"Send a copy".*checked/, /"Notes" = "Call before delivery"/, /Chair \| 4/, /Payment overdue/, /"Archive".*disabled/, /clickable "Open menu" \[/,
    /"Card".*secret filled/, /"Password".*password filled/, /"Code".*secret filled/]) assert.match(view, expected);
  assert.match(view, /"See the terms first\."/);
  assert.doesNotMatch(view, /"Orders Clients"/, 'links are not repeated as text');
  assert.match(view, /word …" \+\d+ chars/, 'cut text says how much is missing');
  assert.doesNotMatch(view, /4111|hunter2|998877|Hidden text|Decorative/);
  const tree = await page.ok('read_page', { tabId });
  for (const expected of [/Total due: 250 EUR/, /"Reference".* = "PO-77"/, /link "the terms" href=/, /cell "Chair"/]) assert.match(tree, expected);
  const refs = [...view.matchAll(/\[([0-9a-z]+_\d+)\]/g)].map((match) => match[1]);
  assert.ok(refs.length >= 9 && refs.every((item) => item.length <= 8), refs.join());
  t.diagnostic(`${refs.length} refs take ${refs.join('').length} of ${view.length} characters`);
  for (const secret of ['4111', 'hunter2', '998877']) {
    assert.ok(!(await page.ok('read_page', { tabId, filter: 'all' })).includes(secret));
    assert.ok(!(await page.ok('find', { tabId, query: 'password' })).includes(secret));
  }
});

test('long pages say what was left out and how to get it', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/dense': `<title>Dense</title><style>*{font-size:7px;margin:0;line-height:8px}p,a{display:inline-block;width:150px}</style>
      ${Array.from({ length: 420 }, (_, i) => `<a href="/${i}">Link number ${i}</a><p>Line of text ${i} with some words</p>`).join('')}`,
    '/long': `<title>Long</title><main>${Array.from({ length: 3000 }, (_, i) => `<p>Paragraph ${i} of the manual.</p>`).join('')}<h2>The end</h2></main>`,
    '/deep': `<title>Deep</title>${'<section><ul><li>'.repeat(20)}<button>Deep button</button>`,
  });
  const page = await browser(t);
  const tabId = await page.open(site.url('/dense'));

  const compact = await page.ok('read_page', { tabId, filter: 'compact' });
  assert.ok(compact.length < 4500);
  const footer = compact.match(/truncated: (\d+) controls or headings and (\d+) text lines left out\. .*max_chars:(\d+)/);
  assert.ok(footer, compact.slice(-300));
  assert.match(compact, /Link number 0/); assert.match(compact, /Line of text 0/);
  const whole = await page.ok('read_page', { tabId, filter: 'compact', max_chars: Number(footer[3]) });
  assert.doesNotMatch(whole, /truncated/, 'the suggested budget is enough');
  const shown = compact.match(/Link number/g).length;
  assert.equal(whole.match(/Link number/g).length - shown, Number(footer[1]), 'the count of omitted controls is exact');

  // Every part of the full tree is reachable by following the footer.
  const seen = new Set();
  let offset = 0, parts = 0;
  for (;;) {
    const part = await page.ok('read_page', { tabId, filter: 'interactive', max_chars: 6000, offset });
    for (const [, number] of part.matchAll(/Link number (\d+)/g)) seen.add(Number(number));
    parts++;
    const next = part.match(/Continue with offset:(\d+)/);
    if (!next) break;
    assert.ok(Number(next[1]) > offset);
    offset = Number(next[1]);
  }
  assert.equal(seen.size, 420);
  assert.ok(parts > 2);

  const long = await page.open(site.url('/long'));
  let text = '', at = 0;
  for (let i = 0; i < 20; i++) {
    const part = await page.ok('get_page_text', { tabId: long, ...(at ? { offset: at } : {}) });
    text += part;
    const next = part.match(/characters \d+-\d+ of \d+\. Continue with offset:(\d+)/);
    if (!next) break;
    at = Number(next[1]);
  }
  for (const number of [0, 700, 1500, 2999]) assert.match(text, new RegExp(`Paragraph ${number} of`));
  assert.match(text, /The end/);

  const deep = await page.open(site.url('/deep'));
  assert.match(await page.ok('read_page', { tabId: deep, filter: 'interactive' }), /Deep button/, 'no hidden depth limit');
  assert.match(await page.ok('read_page', { tabId: deep, filter: 'all', depth: 5 }), /deeper elements left out by depth/);
});

test('a ref belongs to one document of one tab', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': '<title>Same</title><button onclick="this.textContent=\'Pressed\'">Target</button>' });
  const page = await browser(t);
  const a = await page.open(site.url()), b = await page.open(site.url());
  const refA = ref(await page.ok('find', { tabId: a, query: 'Target' }), 'Target');
  const wrong = await page.call('computer', { tabId: b, action: 'left_click', ref: refA });
  assert.equal(wrong.structuredContent.error.code, 'wrong_tab_ref');
  await page.ok('navigate', { tabId: a, url: site.url() });
  const old = await page.call('computer', { tabId: a, action: 'left_click', ref: refA });
  assert.equal(old.structuredContent.error.code, 'stale_ref');
  for (const tabId of [a, b]) assert.equal(await page.evaluate(tabId, 'document.querySelector("button").textContent'), 'Target');
  const fresh = ref(await page.ok('read_page', { tabId: a, filter: 'compact' }), 'Target');
  await page.evaluate(a, 'document.querySelector("button").replaceWith(document.querySelector("button").cloneNode(true));1');
  assert.equal((await page.call('computer', { tabId: a, action: 'left_click', ref: fresh })).structuredContent.error.code, 'stale_ref');
});

test('find says what it matches, how many there are, and when a match is only partial', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, { '/': `<title>Find</title>${'<button>Add to basket</button>'.repeat(30)}<input type="search" placeholder="Search products"><button>Log in</button>` });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  assert.match(await page.ok('find', { tabId, query: 'add to basket button' }), /Found 30 element\(s\).*best 20 shown/);
  assert.match(await page.ok('find', { tabId, query: 'search box' }), /Search products/);
  assert.match(await page.ok('find', { tabId, query: 'log in to account' }), /No element has all the words[\s\S]*Log in/);
  assert.match(await page.ok('find', { tabId, query: 'zebra' }), /No elements found/);
});

test('frames and shadow roots are read, clicked and filled in place', { skip: !binary, timeout: 60000 }, async (t) => {
  let site;
  const inner = (title) => `<title>${title}</title><body style="margin:0"><h2>${title}</h2><input aria-label="${title} field"><button onclick="document.querySelector('h2').textContent='${title} done '+document.querySelector('input').value">${title} button</button>`;
  site = await pages(t, {
    '/': (request, response) => { response.setHeader('content-type', 'text/html'); response.end(`<title>Frames</title><h1>Host page</h1>
      <iframe title="Local" src="/local" width=400 height=120></iframe><iframe title="Remote" src="${site.other('/remote')}" width=400 height=120></iframe>
      <iframe title="Nested" src="/nest" width=500 height=200></iframe><div id=open></div><div id=closed></div>
      <script>const make=(id,mode)=>{const root=document.getElementById(id).attachShadow({mode});root.innerHTML='<p>'+id+' shadow text</p><button>'+id+' shadow button</button>';
        root.querySelector('button').onclick=()=>root.querySelector('p').textContent=id+' shadow pressed'};make('open','open');make('closed','closed')</script>`); },
    '/local': inner('Local'), '/remote': inner('Remote'),
    '/nest': (request, response) => { response.setHeader('content-type', 'text/html'); response.end(`<body style="margin:0"><p>Middle</p><iframe src="${site.other('/leaf')}" width=400 height=120></iframe>`); },
    '/leaf': inner('Leaf'),
  });
  const page = await browser(t, { flags: ['--site-per-process'] });
  const tabId = await page.open(site.url());
  const view = await page.ok('read_page', { tabId, filter: 'compact' });
  for (const name of ['Local', 'Remote', 'Leaf']) {
    assert.match(view, new RegExp(`heading "${name}"`));
    await page.ok('form_input', { tabId, ref: ref(view, `"${name} field"`), value: 'x7' });
    const clicked = await page.ok('computer', { tabId, action: 'left_click', ref: ref(view, `"${name} button"`) });
    assert.match(clicked, new RegExp(`${name} done x7`), 'the effect inside the frame is reported');
  }
  for (const id of ['open', 'closed']) {
    assert.match(view, new RegExp(`${id} shadow text`));
    assert.match(await page.ok('computer', { tabId, action: 'left_click', ref: ref(view, `"${id} shadow button"`) }), new RegExp(`${id} shadow pressed`));
  }
  assert.match(await page.ok('find', { tabId, query: 'Leaf button' }), /Leaf button/);
  assert.match(await page.ok('get_page_text', { tabId }), /Frame http:\/\/localhost[\s\S]*Remote done x7/);
  // Something covering the frame in the parent page protects the target too.
  await page.evaluate(tabId, 'document.body.insertAdjacentHTML("beforeend","<div style=\'position:fixed;inset:0;background:white\'>Cover</div>");1');
  const covered = await page.call('computer', { tabId, action: 'left_click', ref: ref(view, '"Remote button"') });
  assert.equal(covered.structuredContent.error.code, 'target_not_actionable');
});
