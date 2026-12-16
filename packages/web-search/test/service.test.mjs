import assert from 'node:assert/strict';
import {once} from 'node:events';
import {randomBytes, randomUUID} from 'node:crypto';
import {request} from 'node:http';
import test from 'node:test';
import {createWebService} from '../dist/service.js';
import {SearchUnavailableError} from '../dist/search-engine.js';

const applications = {
  app: ['a', 'browse'], second: ['b', 'browse'], operator: ['a', 'operator'],
  lookup: ['c', 'read'], monitor: ['metrics', 'monitor'],
};
async function fixture(t, overrides = {}) {
  const clients = Object.values(applications).map(([app, access]) => ({
    app, access, token: randomBytes(32).toString('hex'), perUser: 12,
  }));
  const credentials = Object.fromEntries(Object.keys(applications).map((name, i) => [name,clients[i].token]));
  const calls = [];
  const service = createWebService({
    clients,
    tools: {
      async search(args, signal) {
        calls.push(args);
        if (args.query === 'delay') await once(signal, 'abort');
        return { results: [{title:'title', url:'https://example.org',snippet:'text'}] };
      },
      async read(args) {
        if (args.url.endsWith('/denied')) throw {isAxiosError:true,response:{status:403,data:'private'}};
        if (args.url.endsWith('/error')) throw new Error('private detail');
        return {url:args.url,title:'public',text:'preview'};
      },
      async close() {},
    },
    browser: {
      async call(scope, args, signal, operator, user) {
        calls.push({scope,args,operator,user});
        return {state:'ready'};
      },
      async close() {},
    },
    ...overrides,
  });
  service.server.listen(0, '127.0.0.1');
  await once(service.server,'listening');
  t.after(() => service.close());
  const origin = 'http://127.0.0.1:' + service.server.address().port;
  async function send(route, args, who='app', overrides={}) {
    const result = await fetch(origin+'/v1/'+route, {
      method: args ? 'POST' : 'GET',
      headers: {Authorization:'Bearer '+credentials[who],'Content-Type':'application/json'},
      body: args ? JSON.stringify({tenant:'t',principal:'p',session:'s',args,...overrides}) : undefined,
    });
    return [result.status,await result.json()];
  }
  return {send, calls, origin, credentials};
}

test('app, tenant, principal and session bind every browser action including takeover',async t=>{
  const {send,calls} = await fixture(t);
  for (const [who,overrides] of [['app',{}],['second',{}],['app',{tenant:'t2'}],['app',{principal:'p2'}],['app',{session:'s2'}]]) {
    assert.equal((await send('browser',{action:'read'},who,overrides))[0],200);
  }
  assert.equal(new Set(calls.map(c => c.scope)).size,5);
  assert.equal(new Set(calls.map(c => c.user)).size,4);
  assert.equal(calls[0].user, calls[4].user);
  assert.equal((await send('operator',{action:'takeover'},'operator'))[0],200);
  assert.equal(calls.at(-1).scope,calls[0].scope);
  assert.equal(calls.at(-1).user,calls[0].user);
  assert.equal(calls.at(-1).operator,true);
  for (const [route,args,who] of [
    ['operator',{action:'resume'},'app'],['browser',{action:'click',ref:randomUUID()},'lookup'],
    ['browser',{action:'screenshot'},'app'],['browser',{action:'resume'},'app'],
    ['operator',{action:'open',url:'https://example.org'},'operator'],['browser',{action:'takeover'},'operator'],
  ]) assert.deepEqual(await send(route,args,who),[403,{error:'forbidden'}]);
  assert.equal(calls.length,6);
});

test('strict requests, no cross-user cache, no sensitive diagnostics or metrics',async t=>{
  const {send,calls} = await fixture(t);
  const args={query:'synthetic private text'};
  assert.equal((await send('search',args,'invalid'))[0],401);
  assert.equal((await send('search',args,'app',{operator:true}))[0],400);
  assert.equal((await send('search',{...args,principal:'other'}))[0],400);
  assert.equal((await send('search',{query:'x'.repeat(17000)}))[0],413);
  assert.equal((await send('search',args))[1].untrusted,true);
  await send('search',args);
  await send('search',args,'app',{principal:'p2'});
  await send('search',args,'second');
  assert.equal(calls.length,3);
  assert.deepEqual(await send('read',{url:'https://example.org/error'}),[502,{error:'web_unavailable'}]);
  assert.equal((await send('metrics',null))[0],404);
  const [status,metrics]=await send('metrics',null,'monitor');
  assert.equal(status,200);
  assert.equal(metrics.counters['a/v1/search/cache'],1);
  assert.ok(!JSON.stringify(metrics).includes(args.query));
});

test('private metrics distinguish empty search and fixed causes without exposing upstream details', async t => {
  const marker = 'synthetic-sensitive-detail';
  const {send} = await fixture(t, {
    tools: {
      async search(args) {
        if (args.query.startsWith('empty')) return { results: [] };
        throw new SearchUnavailableError(['dns', 'timeout', 'dns', marker]);
      },
      async read() {
        throw { isAxiosError: true, response: { status: 503, data: marker } };
      },
      async close() {},
    },
  });
  assert.deepEqual(await send('search',{query:'empty '+marker}),[200,{result:{results:[]},untrusted:true}]);
  assert.deepEqual(await send('search',{query:marker}),[502,{error:'web_unavailable'}]);
  assert.deepEqual(await send('read',{url:'https://example.org/'+marker}),[502,{error:'web_unavailable'}]);
  assert.equal((await send('metrics',null))[0],404);
  const [status,metrics]=await send('metrics',null,'monitor');
  assert.equal(status,200);
  assert.equal(metrics.counters['a/v1/search/results/empty'],1);
  assert.equal(metrics.counters['a/v1/search/failure/dns'],1);
  assert.equal(metrics.counters['a/v1/search/failure/timeout'],1);
  assert.equal(metrics.counters['a/v1/read/failure/http_server'],1);
  assert.doesNotMatch(JSON.stringify(metrics),new RegExp(marker));
});

test('quota applies even on cache hits, another user retains access',async t=>{
  const {send} = await fixture(t);
  for(let i=0;i<12;i++) assert.equal((await send('search',{query:'a'}))[0],200);
  assert.equal((await send('search',{query:'a'}))[0],429);
  assert.equal((await send('search',{query:'a'},'app',{principal:'other'}))[0],200);
});

test('deadline aborts work without caching a late result and restores capacity',async t=>{
  const {send,calls} = await fixture(t,{timeoutMs:50,maxActive:1});
  for(let i=0;i<2;i++) assert.equal((await send('search',{query:'delay'}))[0],504);
  assert.equal(calls.length,2);
  assert.equal((await send('search',{query:'ok'}))[0],200);
});

test('a provider ignoring cancellation cannot hold the response or reuse its slot early', {timeout:3000}, async t=>{
  let resume;
  const stalled = new Promise(resolve => { resume=resolve; });
  let calls=0;
  const {send}=await fixture(t,{timeoutMs:75,maxActive:1,tools:{
    async search() {
      if (++calls === 1) await stalled;
      return {results:[{title:'synthetic'}]};
    },
    async close() { resume(); },
  }});
  assert.deepEqual(await send('search',{query:'same'}),[504,{error:'web_timeout'}]);
  assert.deepEqual(await send('search',{query:'same'}),[503,{error:'web_busy'}]);
  resume();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal((await send('search',{query:'same'}))[0],200);
  assert.equal(calls,2);
});

test('a partial request cannot outlive the operation deadline', {timeout:3000}, async t=>{
  const {origin,credentials,calls}=await fixture(t,{timeoutMs:75});
  const client=request(origin+'/v1/search',{method:'POST',headers:{
    Authorization:'Bearer '+credentials.app,'Content-Type':'application/json','Content-Length':200,
  }});
  t.after(()=>client.destroy());
  client.write('{');
  const [response]=await once(client,'response');
  const body=[];
  for await (const chunk of response) body.push(chunk);
  assert.equal(response.statusCode,504);
  assert.equal(response.headers.connection,'close');
  assert.deepEqual(JSON.parse(Buffer.concat(body)),{error:'web_timeout'});
  assert.equal(calls.length,0);
});

test('source refusal is distinct from gateway authorization and transient outages', async t => {
  const {send} = await fixture(t);
  assert.deepEqual(await send('read',{url:'https://example.org/denied'}), [502,{error:'source_refused'}]);
  assert.deepEqual(await send('read',{url:'https://example.org/error'}), [502,{error:'web_unavailable'}]);
});
