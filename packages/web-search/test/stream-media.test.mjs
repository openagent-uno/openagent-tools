import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {once} from 'node:events';
import {createServer} from 'node:http';
import test from 'node:test';
import {WebTools} from '../dist/web.js';
import {createWebService} from '../dist/service.js';
import {randomBytes} from 'node:crypto';

const fixture = async t => {
  let type, body;
  const server = createServer((_, res) => res.writeHead(200, {'Content-Type': type}).end(body));
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const tools = new WebTools({isBlockedAddress: address => address !== '127.0.0.1'});
  t.after(async () => { server.closeAllConnections(); server.close(); await tools.close(); });
  return {tools, url(file, mime, bytes) {
    type = mime;
    body = bytes;
    return 'http://127.0.0.1:' + server.address().port + '/' + file;
  }};
};

test('requires whole media, matching type and a bounded response', async t => {
  const {tools, url} = await fixture(t);
  const frame = Buffer.alloc(417);
  frame.set([0xff, 0xfb, 0x90, 0]);
  const track = Buffer.concat([frame, frame]);
  const direct = url('sample.mp3', 'application/octet-stream', track);
  const page = await tools.read({url: direct});
  assert.deepEqual(page.attachment, {filename:'sample.mp3', mimeType:'audio/mpeg', data:track.toString('base64')});
  const previous = process.env.MAX_AUDIO_VIDEO_BYTES;
  try {
    process.env.MAX_AUDIO_VIDEO_BYTES = '100';
    await assert.rejects(tools.read({url:direct}), {code:'response_too_large'});
  } finally {
    if (previous === undefined) delete process.env.MAX_AUDIO_VIDEO_BYTES;
    else process.env.MAX_AUDIO_VIDEO_BYTES = previous;
  }
  for (const [name, mime, bytes] of [
    ['bad.mp3','audio/mpeg',track.subarray(0, -1)],
    ['bad.mp3','audio/mpeg',Buffer.from('ID3with no audio frames')],
    ['bad.mp3','audio/mpeg',Buffer.from('<html>not media</html>')],
    ['bad.mp4','video/mp4',track],
    ['bad.mp4','video/mp4',Buffer.from('0000ftypisommoovvidemdat')],
  ]) await assert.rejects(tools.read({url:url(name, mime, bytes)}), {code:'unsupported_binary'});
});

test('private read preserves encoded MP3 and MP4 through a real HTTP origin and service',
  {skip:spawnSync('ffmpeg', ['-version']).status !== 0}, async t => {
    const {tools, url} = await fixture(t);
    const token = randomBytes(32).toString('hex');
    const service = createWebService({clients:[{app:'fixture', access:'read', token}], tools});
    service.server.listen(0, '127.0.0.1');
    await once(service.server, 'listening');
    t.after(() => service.close());
    for (const [ext, mimeType, source, args] of [
      ['mp3','audio/mpeg','sine=frequency=440',[]],
      ['mp4','video/mp4','color=size=32x32',['-movflags','empty_moov+frag_keyframe']],
    ]) {
      const bytes = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',source,
        '-t','0.2','-threads','1',...args,'-f',ext,'pipe:1']);
      const filename = 'test.' + ext;
      const response = await fetch('http://127.0.0.1:' + service.server.address().port + '/v1/read', {
        method:'POST', headers:{Authorization:'Bearer ' + token, 'Content-Type':'application/json'},
        body:JSON.stringify({tenant:'a',principal:'b',session:'one',args:{url:url(filename, mimeType, bytes)}}),
      });
      assert.equal(response.status, 200);
      const {result, untrusted} = await response.json();
      assert.equal(untrusted, true);
      assert.equal(result.text, '');
      assert.deepEqual(result.attachment, {filename, mimeType, data:bytes.toString('base64')});
    }
  });
