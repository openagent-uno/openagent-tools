const test=require('node:test'),assert=require('node:assert/strict'),fs=require('node:fs'),os=require('node:os'),path=require('node:path');
const {ComputerExecutor,computerActionTimeoutMs,interruptedOutcome}=require('../dist');
const posix={skip:process.platform==='win32'};

// A stand-in helper: records every start and request, and never answers `hang`.
function fixture(options={}){
 const root=fs.mkdtempSync(path.join(os.tmpdir(),'openagent-executor-')),log=path.join(root,'log'),binary=path.join(root,'helper');
 fs.writeFileSync(log,'');
 fs.writeFileSync(binary,`#!${process.execPath}
const fs=require('fs'),log=value=>fs.appendFileSync(${JSON.stringify(log)},JSON.stringify(value)+'\\n');log({start:process.pid});
require('readline').createInterface({input:process.stdin}).on('line',line=>{const request=JSON.parse(line);log(request);
 if(request.mode==='hang')return;if(request.mode==='exit')process.exit(3);
 const answer=()=>process.stdout.write(JSON.stringify(request.mode==='refuse'?{id:request.id,ok:false,error:'invalid_key: refused',...request.extra}:{id:request.id,ok:true,result:request.action==='hello'?{protocol:'openagent-desktop/1'}:{ok:true,n:request.n}})+'\\n');
 request.mode==='slow'?setTimeout(answer,150):answer();});
`);fs.chmodSync(binary,0o755);
 const executor=new ComputerExecutor(binary,options),rows=()=>fs.readFileSync(log,'utf8').split('\n').filter(Boolean).map(JSON.parse);
 return {executor,binary,starts:()=>rows().filter(row=>row.start).length,sent:action=>rows().filter(row=>row.action===action),
  call:(args,signal,context)=>executor.invoke({tool:'computer',args},signal,context),close(){executor.stop();fs.rmSync(root,{recursive:true,force:true});}};
}
const waitFor=async check=>{for(let i=0;i<200;i++){if(check())return;await new Promise(resolve=>setTimeout(resolve,10));}assert.fail('condition not reached');};

test('a cancelled input call reports an unknown outcome, is not repeated, and the next call works',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const abort=new AbortController(),hanging=f.call({action:'click',mode:'hang'},abort.signal);
  const rejected=assert.rejects(hanging,error=>error.code==='computer_outcome_unknown'&&error.outcome==='unknown');
  await waitFor(()=>f.sent('click').length===1);abort.abort();await rejected;
  assert.deepEqual(await f.call({action:'key',n:1}),{ok:true,n:1});
  assert.equal(f.sent('click').length,1);assert.equal(f.starts(),2);
 }finally{f.close();}
});

test('ending a helper leaves shells and files working',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const abort=new AbortController(),shell=f.executor.invoke({tool:'shell',args:{command:'sleep 0.4; echo done'}});
  const hanging=assert.rejects(f.call({action:'screenshot',mode:'hang'},abort.signal),error=>error.code==='computer_cancelled'&&error.outcome==='no_effect');
  await waitFor(()=>f.sent('screenshot').length===1);abort.abort();await hanging;
  assert.equal((await shell).output.trim(),'done');
  assert.match((await f.executor.invoke({tool:'read_file',args:{path:f.binary}})).text,/desktop\/1/);
 }finally{f.close();}
});

test('requests that were never sent survive the end of a helper and run once, in order',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const abort=new AbortController(),hanging=assert.rejects(f.call({action:'click',mode:'hang'},abort.signal),/computer_outcome_unknown/);
  const next=[f.call({action:'key',n:1}),f.call({action:'type',n:2})];await waitFor(()=>f.sent('click').length===1);
  assert.equal(f.sent('key').length,0);abort.abort();await hanging;
  assert.deepEqual((await Promise.all(next)).map(value=>value.n),[1,2]);assert.equal(f.sent('key').length,1);assert.equal(f.sent('type').length,1);
 }finally{f.close();}
});

test('a request cancelled while it waits is never sent and does not end the helper',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const abort=new AbortController(),slow=f.call({action:'click',mode:'slow',n:1});
  const waiting=assert.rejects(f.call({action:'type'},abort.signal),error=>error.code==='computer_cancelled'&&error.outcome==='no_effect');abort.abort();await waiting;
  assert.equal((await slow).n,1);assert.equal(f.sent('type').length,0);assert.equal(f.starts(),1);
 }finally{f.close();}
});

test('a helper that exits by itself is replaced, and its action is not repeated',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();await assert.rejects(f.call({action:'drag',mode:'exit'}),/computer_outcome_unknown/);
  assert.equal((await f.call({action:'monitors',n:4})).n,4);assert.equal(f.sent('drag').length,1);
 }finally{f.close();}
});

test('helper errors pass through unchanged and keep the helper',posix,async()=>{
 const f=fixture();try{await f.executor.start();await assert.rejects(f.call({action:'key',mode:'refuse'}),/^Error: invalid_key: refused$/);assert.equal((await f.call({action:'key',n:2})).n,2);assert.equal(f.starts(),1);}finally{f.close();}
});

test('a refusal keeps its code and says what was sent',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const refused=(extra,code,sent)=>assert.rejects(f.call({action:'act',mode:'refuse',extra}),error=>error.name==='ComputerHelperError'&&error.message==='invalid_key: refused'&&error.code===code&&error.sent===sent);
  await refused({code:'invalid_key',sent:'no'},'invalid_key','no');await refused({code:'operation_failed'},'operation_failed','unknown');
 }finally{f.close();}
});

test('a missing screen permission is checked by a new helper next time',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();await assert.rejects(f.call({action:'screenshot',mode:'refuse',extra:{error:'screen_recording_permission_required: grant it'}}),/screen_recording/);
  assert.equal((await f.call({action:'monitors',n:1})).n,1);assert.equal(f.starts(),2);
 }finally{f.close();}
});

test('an absent helper leaves shell and file operations disconnected',async()=>{
 const root=fs.mkdtempSync(path.join(os.tmpdir(),'openagent-missing-'));
 const executor=new ComputerExecutor(path.join(root,'missing'));
 try{
  await assert.rejects(executor.start(),/computer_helper_not_packaged/);
  await assert.rejects(executor.invoke({tool:'shell',args:{command:'echo probe'}}),/computer_disconnected/);
  await assert.rejects(executor.invoke({tool:'write_file',args:{path:path.join(root,'probe'),text:'probe'}}),/computer_disconnected/);
  assert.deepEqual(fs.readdirSync(root),[]);
 }finally{executor.stop();fs.rmSync(root,{recursive:true,force:true});}
});

test('the first handshake must finish before dispatch and stop cancels it',posix,async()=>{
 const f=fixture();try{
  const startup=f.executor.start();
  const early=assert.rejects(f.executor.invoke({tool:'read_file',args:{path:f.binary}}),/computer_disconnected/);
  await Promise.all([startup,early]);
  f.executor.stop();
  const rejected=assert.rejects(f.executor.start());
  f.executor.stop();
  await rejected;
  await assert.rejects(f.executor.invoke({tool:'shell',args:{command:'true'}}),/computer_disconnected/);
  await Promise.all([f.executor.start(),f.executor.start()]);
  assert.equal((await f.call({action:'monitors',n:1})).n,1);
  assert.deepEqual(f.sent('click'),[]);
 }finally{f.close();}
});

test('stop is final until the host starts again',posix,async()=>{
 const f=fixture();try{
  await assert.rejects(f.call({action:'monitors'}),/computer_disconnected/);await f.executor.start();f.executor.stop();
  await assert.rejects(f.call({action:'monitors'}),/computer_disconnected/);await assert.rejects(f.executor.invoke({tool:'shell',args:{command:'true'}}),/computer_disconnected/);
  assert.equal(f.starts(),1);await f.executor.start();assert.equal((await f.call({action:'monitors',n:1})).n,1);
 }finally{f.close();}
});

test('window calls carry a session scope the caller cannot choose',posix,async()=>{
 const f=fixture();try{
  await f.executor.start();const context=sessionId=>({workspaceId:'w',computerId:'c',generation:1,actorUserId:'u',sessionId});
  await f.call({action:'observe',scope:'someone-else'},undefined,context('one'));await f.call({action:'observe'},undefined,context('one'));await f.call({action:'act'},undefined,context('two'));
  const [first,second]=f.sent('observe'),[third]=f.sent('act');assert.match(first.scope,/^[0-9a-f]{32}$/);assert.equal(first.scope,second.scope);assert.notEqual(first.scope,third.scope);
 }finally{f.close();}
});

test('time limits follow the call and stay bounded',()=>{
 assert.equal(computerActionTimeoutMs({action:'click'}),6000);assert.equal(computerActionTimeoutMs({action:'screenshot'}),15000);
 assert.equal(computerActionTimeoutMs({action:'act',timeout_ms:2000}),8000);assert.equal(computerActionTimeoutMs({action:'act',timeout_ms:1e9}),21000);
 assert.equal(computerActionTimeoutMs({action:'observe',wait:{timeout_ms:5000}}),11000);assert.equal(computerActionTimeoutMs({action:'observe'}),16000);
 assert.equal(interruptedOutcome({action:'click'},true,'timeout').code,'computer_outcome_unknown');assert.equal(interruptedOutcome({action:'click'},false,'timeout').code,'computer_timeout');assert.equal(interruptedOutcome({action:'observe'},true,'timeout').code,'computer_timeout');
});
