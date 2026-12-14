import {test} from 'node:test';
import assert from 'node:assert/strict';
import {messageReactions} from '../index.js';
test('reads human feedback and changes only an authorized reaction',async()=>{
  const saved=[];
  const store={recent:async()=>[{id:'a',role:'user',reactions:{me:'👍'}}],save:async(...args)=>saved.push(args)};
  assert.equal((await messageReactions({},store)).messages[0].reactions.me,'👍');
  for(const args of [{message_id:'b',emoji:'👍'},{actor:'a'},{message_id:'a',emoji:'text'}])
    await assert.rejects(messageReactions(args,store));
  for(const emoji of ['❤️','']) await messageReactions({message_id:'a',emoji},store);
  assert.deepEqual(saved,[['a','❤️'],['a',null]]);
});
