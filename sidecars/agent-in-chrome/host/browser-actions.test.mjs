import assert from 'node:assert/strict';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { binary, browser, pages } from './test-fixture.mjs';

const ref = (text, label) => text.split('\n').find((line) => line.includes(label))?.match(/\[(\w+_\d+)\]/)?.[1];
const images = (result) => result.content.filter((item) => item.type === 'image').length;

test('pointer input works in a background tab without activating it', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/': `<title>Background</title><style>body{margin:0;height:4000px}#menu{position:absolute;left:20px;top:20px;width:120px;height:30px}
        #menu p{display:none}#menu:hover p{display:block}#track{position:absolute;left:20px;top:100px;width:400px;height:20px;background:#ccc}
        #knob{position:absolute;left:0;top:0;width:20px;height:20px;background:#333}#item,#bin{position:absolute;top:160px;width:80px;height:40px;background:#eee}#item{left:20px}#bin{left:300px}</style>
      <div id=menu>Menu<p>Hidden entry</p></div><div id=track><div id=knob></div></div>
      <div id=item draggable=true>Card</div><div id=bin>Bin</div>
      <script>let held=false;knob.onmousedown=()=>held=true;onmousemove=e=>{if(held)knob.style.left=(e.clientX-20)+'px'};onmouseup=()=>held=false;
      let zoom=0;addEventListener('wheel',e=>{if(e.ctrlKey){e.preventDefault();zoom++}},{passive:false});
      item.ondragstart=e=>e.dataTransfer.setData('text/plain','card-7');bin.ondragover=e=>e.preventDefault();bin.ondrop=e=>{e.preventDefault();bin.textContent='Dropped '+e.dataTransfer.getData('text/plain')};
      let frames=0;(function tick(){frames++;requestAnimationFrame(tick)})();</script>`,
    '/front': '<title>Front</title><h1>The person is here</h1>',
  });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const front = await page.open(site.url('/front'));
  // Bring another tab to the front the way a person would.
  const { targetInfos } = await page.cdp.send('Target.getTargets');
  await page.cdp.send('Target.activateTarget', { targetId: targetInfos.find((item) => item.title === 'Front').targetId });
  await delay(200);
  // Attach independently: this session has no focus emulation of its own.
  const visible = async (title) => {
    const target = (await page.cdp.send('Target.getTargets')).targetInfos.find((item) => item.title === title);
    const { sessionId } = await page.cdp.send('Target.attachToTarget', { targetId: target.targetId, flatten: true });
    const { windowId } = await page.cdp.send('Browser.getWindowForTarget', { targetId: target.targetId });
    await page.cdp.send('Target.detachFromTarget', { sessionId });
    return windowId;
  };
  assert.ok(await visible('Front'));
  const timed = async (name, args) => {
    const started = Date.now();
    const text = await page.ok(name, { tabId, ...args });
    assert.ok(Date.now() - started < 4000, `${args.action} took ${Date.now() - started} ms`);
    return text;
  };

  assert.match(await timed('computer', { action: 'hover', coordinate: [60, 30] }), /Hidden entry/);
  await timed('computer', { action: 'left_click_drag', start_coordinate: [30, 110], coordinate: [330, 110] });
  assert.equal(await page.evaluate(tabId, 'knob.style.left'), '310px');
  await timed('computer', { action: 'left_click_drag', start_coordinate: [40, 180], coordinate: [340, 180] });
  assert.equal(await page.evaluate(tabId, 'bin.textContent'), 'Dropped card-7');
  await timed('computer', { action: 'scroll', coordinate: [600, 400], scroll_direction: 'down', modifiers: 'ctrl' });
  assert.ok(await page.evaluate(tabId, 'zoom') >= 1, 'the page receives the modified wheel');
  assert.match(await timed('computer', { action: 'scroll', coordinate: [600, 400], scroll_direction: 'down', scroll_amount: 5 }), /Scrolled: y=\d+\/4000/);
  const before = await page.evaluate(tabId, 'frames');
  await delay(500);
  assert.ok(await page.evaluate(tabId, 'frames') - before > 15, 'animations keep running in the background');
  assert.equal(await page.evaluate(front, 'scrollY'), 0);
});

test('an action waits for its effect and returns only what changed', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/': `<title>Settle</title><style>body{height:3000px}</style><h1>Orders</h1><button id=slow onclick="fetch('/data').then(r=>r.text()).then(x=>out.textContent=x)">Load</button>
      <button onclick="fetch('/data').then(r=>r.text()).then(x=>setTimeout(()=>out.textContent='Rendered '+x,90))">Render</button>
      <button id=late onclick="setTimeout(()=>{out.textContent='step one';},100);setTimeout(()=>{out.textContent='step two';},200)">Later</button>
      <button id=busy onclick="setInterval(()=>{out.textContent='tick '+performance.now()},40)">Tick</button>
      <button id=none>Nothing</button><button onclick="location.href='/next?token=private'">Go</button><button onclick="window.open('/next','_blank')">Popup</button>
      <label>Amount <input type=number value=3></label><p id=out>empty</p>${Array.from({ length: 30 }, (_, i) => `<p>Static line ${i}</p>`).join('')}`,
    '/data': (request, response) => setTimeout(() => response.end('Loaded 12 orders'), 700),
    '/next': (request, response) => setTimeout(() => { response.setHeader('content-type', 'text/html'); response.end('<title>Next</title><h1>Receipt</h1><button>Print</button>'); }, 400),
  });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const view = await page.ok('read_page', { tabId, filter: 'compact' });
  const act = (action, args = {}) => page.call('computer', { tabId, action, ...args });
  const click = async (label, args) => page.textOf(await act('left_click', { ref: ref(view, label), ...args }));

  const loaded = await click('Load');
  assert.match(loaded, /Loaded 12 orders/, 'waits for the request the click started');
  assert.doesNotMatch(loaded, /Static line/, 'unchanged content is not repeated');
  assert.ok(loaded.length < 200, loaded);
  assert.match(await click('Render'), /Rendered Loaded/, 'also waits for the page to show the response');
  assert.match(await click('Later'), /step two/, 'waits until the page stops changing');
  assert.match(await click('Nothing'), /Focus: button "Nothing" \[\w+\]\nNo other visible change/);
  assert.match(await click('Nothing'), /No visible change/);

  const typed = await page.ok('form_input', { tabId, ref: ref(view, 'Amount'), value: 12 });
  assert.match(typed, /~ .*Amount.* = "12"/);
  assert.ok(typed.length < 200, typed);

  const scrolled = await act('scroll', { scroll_direction: 'down' });
  assert.equal(images(scrolled), 0, 'a scroll returns text only');
  assert.match(page.textOf(scrolled), /Scrolled: y=300\/\d+/);
  assert.equal(images(await act('scroll', { scroll_direction: 'up', screenshot: true })), 1);
  assert.equal(await page.ok('computer', { tabId, action: 'hover', coordinate: [5, 5], observe: 'none' }), 'Hovered at (5, 5)');
  assert.match(await page.ok('computer', { tabId, action: 'hover', coordinate: [5, 5], observe: 'compact' }), /Viewport[\s\S]*Static line 3/);

  const popup = await click('Popup');
  const opened = Number(popup.match(/Opened tab (\d+)/)?.[1]);
  assert.ok(opened && opened !== tabId, popup);
  assert.match(await page.ok('read_page', { tabId: opened, filter: 'compact' }), /Receipt/);

  const started = Date.now();
  assert.match(await click('Tick'), /still changing/);
  assert.ok(Date.now() - started < 4000, 'a page that never rests is still bounded');
  const next = await click('Go');
  assert.match(next, /Page: \S+\/next\?… "Next"[\s\S]*Receipt/);
  assert.doesNotMatch(next, /private/);
});

test('navigate reports failure, HTTP errors, redirects, downloads and history truthfully', { skip: !binary, timeout: 60000 }, async (t) => {
  const site = await pages(t, {
    '/': '<title>Home</title><h1>Home</h1><a href="#part">Part</a><p id=part>Part</p>', '/two': '<title>Two</title><h1>Two</h1>',
    '/moved': (request, response) => { response.writeHead(302, { location: '/two' }); response.end(); },
    '/script': '<script>location.replace("/two")</script>',
    '/error': (request, response) => { response.writeHead(500, { 'content-type': 'text/html' }); response.end('<h1>Broken</h1>'); },
    '/none': (request, response) => { response.writeHead(204); response.end(); },
    '/file': (request, response) => { response.writeHead(200, { 'content-disposition': 'attachment; filename="report.csv"', 'content-type': 'text/csv' }); response.end('a,b'); },
    '/slow': '<title>Slow</title><h1>Slow page</h1><img src="/hang">', '/hang': () => {},
  });
  const page = await browser(t);
  const tabId = await page.open(site.url());
  const go = (url, args = {}) => page.call('navigate', { tabId, url, ...args });
  const home = () => page.ok('navigate', { tabId, url: site.url() });

  const refused = await go('http://127.0.0.1:1/');
  assert.equal(refused.isError, true);
  assert.match(page.textOf(refused), /Navigation failed: net::ERR_/);
  await home();
  const none = await go(site.url('/none'));
  assert.equal(none.isError, true);
  assert.match(page.textOf(none), /no page was loaded[\s\S]*stays at/);
  assert.match(await page.ok('navigate', { tabId, url: site.url('/file') }), /download/);
  assert.match(await page.ok('navigate', { tabId, url: site.url('/error') }), /HTTP 500[\s\S]*Broken/);
  for (const path of ['/moved', '/script']) {
    const text = await page.ok('navigate', { tabId, url: site.url(path) });
    assert.match(text, /Two/, path);
  }
  await home();
  assert.match(await page.ok('navigate', { tabId, url: site.url('/#part') }), /#part/);
  const slow = await page.ok('navigate', { tabId, url: site.url('/slow') });
  assert.match(slow, /still loading[\s\S]*Slow page/);
  const quick = Date.now();
  assert.match(await page.ok('navigate', { tabId, url: site.url('/slow'), observe: 'compact' }), /Slow page/);
  assert.ok(Date.now() - quick < 3000);

  const fresh = await page.open(site.url());
  await page.ok('navigate', { tabId: fresh, url: site.url('/two') });
  assert.match(await page.ok('navigate', { tabId: fresh, url: 'back' }), /Home/);
  assert.match(await page.ok('navigate', { tabId: fresh, url: 'forward' }), /Two/);
  const stuck = await page.call('navigate', { tabId: fresh, url: 'forward' });
  assert.equal(stuck.structuredContent.error.code, 'no_history');
});
