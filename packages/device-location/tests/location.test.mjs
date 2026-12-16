import test from 'node:test';
import assert from 'node:assert/strict';
import {locationTool, deviceLocation, validLocation, normalizeLocation} from '../index.js';
const point = {latitude:1.234562,longitude:-10.09871,accuracy:4,capturedAt:Date.now()};
test('only the authorized reader can supply a snapshot', async()=>{
  assert.equal(locationTool.name,'get_current_location');
  assert.equal(locationTool.inputSchema.additionalProperties,false);
  const read=async()=>point;
  assert.deepEqual(await deviceLocation({},{read}),{status:'available',latitude:1.235,longitude:-10.099,accuracy:100,capturedAt:point.capturedAt});
  assert.equal(normalizeLocation({...point,accuracy:3100.2}).accuracy,3101);
  for(const arg of [null,[],{user:'other'},{latitude:1}])
    await assert.rejects(deviceLocation(arg,{read:async()=>assert.fail()}),TypeError);
  await assert.rejects(deviceLocation({},{read:async()=>{throw Error('Forbidden')}}),/Forbidden/);
});
test('no fallback or coordinate echoes for missing, expired or malformed data',async()=>{
  for (const item of [null,undefined,[],{},...[
    {latitude:91},{longitude:-181},{accuracy:-1},{accuracy:Infinity},{accuracy:true},{altitude:5},
    {capturedAt:point.capturedAt-121000},{capturedAt:point.capturedAt+20000},{capturedAt:{}}
  ].map(p=>({...point,...p}))]){
    assert.equal(validLocation(item),false);
    const result=await deviceLocation({},{read:async()=>item});
    assert.equal(result.status,'not_shared');assert.ok(!('latitude' in result));
  }
});

import {LocationRequests} from '../index.js';
import {setTimeout as sleep} from 'node:timers/promises';
test('broker challenges only a verified run and resolves one normalized response', async()=>{
  const broker = new LocationRequests();
  const key=['user','session','turn'];
  const other=['user','other','turn'];
  assert.equal(broker.pending(key),null);
  await assert.rejects(broker.request(['user']),TypeError);
  const first=broker.request(key), second=broker.request(key);
  const challenge=broker.pending(key);
  assert.deepEqual(Object.keys(challenge).sort(),['expiresAt','requestId']);
  assert.equal(broker.pending(other),null);
  assert.equal(broker.respond(other,challenge.requestId,point),false);
  assert.equal(broker.respond(key,'wrong',point),false);
  assert.equal(broker.respond(key,challenge.requestId,{...point,accuracy:-3}),false);
  assert.equal(broker.respond(key,challenge.requestId,point),true);
  assert.equal(broker.respond(key,challenge.requestId,point),false);
  assert.equal(broker.pending(key),null);
  assert.deepEqual(await first,normalizeLocation(point));
  assert.deepEqual(await second,normalizeLocation(point));
});
test('denial, cancellation and expiry do not cause another prompt',async()=>{
  for (const reason of ['deny','cancel','timeout']) {
    const key=['owner','private',reason];
    const broker=new LocationRequests(20);
    const result=broker.request(key), request=broker.pending(key);
    if (reason==='timeout') await sleep(30);
    if (reason==='cancel') broker.cancel(key);
    if (reason==='deny') assert.equal(broker.respond(key,request.requestId,null),true);
    assert.equal(await result,null);
    assert.equal(await broker.request(key),null);
    assert.equal(broker.pending(key),null);
    assert.equal(broker.respond(key,request.requestId,point),false);
  }
});

test('fresh checks in the same session require a separate device response for each turn', async () => {
  assert.match(locationTool.description, /fresh call.*follow-ups/);
  const broker = new LocationRequests();
  const first = ['principal', 'chat', 'one'];
  const next = ['principal', 'chat', 'two'];
  const a = broker.request(first);
  const accepted = broker.pending(first);
  assert.equal(broker.respond(first, accepted.requestId, {...point, capturedAt:Date.now()}), true);
  assert.equal((await a).latitude, 1.235);
  const b = broker.request(next);
  const challenge = broker.pending(next);
  assert.notEqual(challenge.requestId, accepted.requestId);
  assert.equal(broker.respond(next, accepted.requestId, point), false);
  assert.equal(broker.respond(next, challenge.requestId, null), true);
  assert.equal(await b, null);
});
