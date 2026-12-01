const test = require('node:test'), assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {HostProcessBridge} = require('../dist');

const selection = {workspaceId: 'workspace', agentId: 'agent', sessionId: 'session', deviceId: 'device', deviceLabel: 'Fixture'};

// A neutral helper that answers initialize only after a delay, then consent at once.
function helper(t, delayMs) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'host-initialize-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const marker = path.join(dir, 'initialize-received');
  const script = path.join(dir, 'helper.cjs');
  fs.writeFileSync(script, `
const fs=require('node:fs');let buffer='';
process.stdin.setEncoding('utf8');
process.stdin.on('data',chunk=>{buffer+=chunk;let i;while((i=buffer.indexOf('\\n'))>=0){
  const frame=JSON.parse(buffer.slice(0,i));buffer=buffer.slice(i+1);
  const reply=result=>process.stdout.write(JSON.stringify({type:'response',id:frame.id,ok:true,result})+'\\n');
  if(frame.type==='initialize'){fs.writeFileSync(${JSON.stringify(marker)},'1');setTimeout(()=>reply({features:{}}),${delayMs});}
  else reply({});
}});
process.stdin.on('end',()=>process.exit(0));
`);
  return {launch: {command: process.execPath, args: [script], source: 'development'}, marker};
}

async function until(predicate) {
  const deadline = Date.now() + 10_000;
  while (!predicate()) {
    if (Date.now() > deadline) throw new Error('fixture helper did not start');
    await new Promise(resolve => setImmediate(resolve));
  }
}

test('a cold helper may take longer than the ordinary 10 s response bound to initialize', async t => {
  const fixture = helper(t, 400);
  t.mock.timers.enable({apis: ['setTimeout']});
  const bridge = new HostProcessBridge(fixture.launch, async () => 'fixture-user');
  t.after(() => bridge.hardStop());
  const starting = bridge.start(selection, 1);
  await until(() => fs.existsSync(fixture.marker));
  // Eleven simulated seconds pass before the helper's reply arrives.
  t.mock.timers.tick(11_000);
  t.mock.timers.reset();
  await starting;
});

test('initialize still has an upper bound: a helper slower than the configured bound is retired', async t => {
  const fixture = helper(t, 5_000);
  t.mock.timers.enable({apis: ['setTimeout']});
  const bridge = new HostProcessBridge(fixture.launch, async () => 'fixture-user');
  t.after(() => bridge.hardStop());
  let settled = false;
  const starting = bridge.start(selection, 1);
  starting.then(() => { settled = true; }, () => { settled = true; });
  const rejected = assert.rejects(starting, /host_tools_timeout/);
  await until(() => fs.existsSync(fixture.marker));
  t.mock.timers.tick(59_999);
  // Half a real second: enough for a timed-out start to retire the helper and reject.
  for (const end = Date.now() + 500; Date.now() < end && !settled;) await new Promise(resolve => setImmediate(resolve));
  assert.equal(settled, false, 'still waiting just before the 60 s default');
  t.mock.timers.tick(1);
  t.mock.timers.reset();
  await rejected;
  await assert.rejects(bridge.catalog(), /host_tools_disconnected/, 'the timed-out helper is not left serving');
});

test('a configured initialize bound is honoured', async t => {
  const fixture = helper(t, 5_000);
  const bridge = new HostProcessBridge(fixture.launch, async () => 'fixture-user', undefined, {initializeTimeoutMs: 150});
  t.after(() => bridge.hardStop());
  const started = Date.now();
  await assert.rejects(bridge.start(selection, 1), /host_tools_timeout/);
  assert.ok(Date.now() - started < 4_000, 'the configured bound, not the helper delay, ended the start');
});

test('initialize bounds must be finite, positive and at most five minutes', () => {
  const account = async () => 'fixture-user';
  const launch = {command: '/must-not-start', args: [], source: 'packaged'};
  for (const initializeTimeoutMs of [0, -1, Number.NaN, Number.POSITIVE_INFINITY, 300_001])
    assert.throws(() => new HostProcessBridge(launch, account, undefined, {initializeTimeoutMs}), RangeError);
  assert.doesNotThrow(() => new HostProcessBridge(launch, account, undefined, {initializeTimeoutMs: 300_000}));
  assert.doesNotThrow(() => new HostProcessBridge(launch, account));
});
