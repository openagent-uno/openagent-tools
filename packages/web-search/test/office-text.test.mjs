import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {randomBytes} from 'node:crypto';
import {once} from 'node:events';
import {createServer} from 'node:http';
import test from 'node:test';
import {createWebService} from '../dist/service.js';
import {WebTools} from '../dist/web.js';
import {officeText} from '../dist/office.js';

const python = spawnSync('python3', ['-I', '-S', '-c', 'import zipfile, resource']).status === 0;
const extraction = python ? test : test.skip;
function archive(parts) {
  const input = Object.entries(parts).map(([name, content]) => [name, Buffer.from(content).toString('base64')]);
  return execFileSync('python3', ['-I', '-S', '-c', `
from base64 import b64decode
import io, json, sys, zipfile
file = io.BytesIO()
with zipfile.ZipFile(file, 'w', compression=zipfile.ZIP_DEFLATED) as archive:
    for name, content in json.load(sys.stdin):
        archive.writestr(name, b64decode(content))
sys.stdout.buffer.write(file.getvalue())
`], {input: JSON.stringify(input)});
}

async function fixture(t) {
  let data;
  const files = createServer((_, res) => res.writeHead(200, {'Content-Type': 'application/octet-stream'}).end(data));
  files.listen(0, '127.0.0.1');
  await once(files, 'listening');
  const token = randomBytes(32).toString('hex');
  const service = createWebService({
    clients: [{app:'fixture', access:'read', token}],
    tools: new WebTools({isBlockedAddress: address => address !== '127.0.0.1'}),
  });
  service.server.listen(0, '127.0.0.1');
  await once(service.server, 'listening');
  t.after(async () => {
    files.closeAllConnections();
    files.close();
    await service.close();
  });
  return async (extension, parts, maxChars) => {
    data = archive(parts);
    const url = 'http://127.0.0.1:' + files.address().port + '/sample.' + extension;
    const response = await fetch('http://127.0.0.1:' + service.server.address().port + '/v1/read', {
      method: 'POST', headers: {Authorization: 'Bearer ' + token, 'Content-Type': 'application/json'},
      body: JSON.stringify({tenant:'t', principal:'p', session:'s', args:{url,maxChars}}),
    });
    assert.equal(response.status, 200);
    const {result, untrusted} = await response.json();
    assert.equal(untrusted, true);
    assert.equal(result.attachment.data, data.toString('base64'));
    return result;
  };
}

extraction('read extracts bounded text from each supported office format and keeps original bytes', async t => {
  const read = await fixture(t);
  const docx = {'word/document.xml': '<w:document xmlns:w="urn:test"><w:p><w:r><w:t>Doc </w:t></w:r>' +
    '<w:r><w:t>text</w:t></w:r></w:p></w:document>', 'word/settings.xml': '<p><t>ignored</t></p>'};
  assert.equal((await read('docx', docx)).text, 'Doc text');
  const short = await read('docx', docx, 3);
  assert.equal(short.text, 'Doc');
  assert.equal(short.truncated, true);
  const slides = await read('pptx', {
    'ppt/presentation.xml':'<presentation/>',
    'ppt/slides/slide10.xml':'<p><t>Ten</t></p>', 'ppt/slides/slide2.xml':'<p><t>Two</t></p>',
  });
  assert.equal(slides.text, 'Two\nTen');
  const sheet = await read('xlsx', {
    'xl/workbook.xml':'<workbook/>', 'xl/sharedStrings.xml':'<sst><si><t>Name</t></si></sst>',
    'xl/worksheets/sheet1.xml':'<sheet><row><c t="s"><v>0</v></c><c t="inlineStr"><is><t>Value</t></is></c>' +
      '<c><f>ignored</f><v>42</v></c></row></sheet>',
  });
  assert.equal(sheet.text, 'Name\tValue\t42');
  for (const extension of ['odt', 'ods', 'odp']) {
    const file = await read(extension, {'content.xml': '<body xmlns:t="urn:test"><t:h>Title</t:h>' +
      '<t:p>Alpha <t:span>&amp; Beta</t:span></t:p></body>'});
    assert.equal(file.text, 'Title\nAlpha & Beta');
  }
});

extraction('blocked or malformed XML falls back to the attachment alone', async t => {
  const read = await fixture(t);
  const dtd = '<!DOCTYPE p [<!ENTITY example "never expand">]><p>&example;</p>';
  for (const xml of [dtd, Buffer.from('\ufeff' + dtd, 'utf16le'), '<p>broken', '<p>' + 'X'.repeat(300000) + '</p>',
    '<n>'.repeat(65) + '<p>deep</p>' + '</n>'.repeat(65)]) {
    assert.equal((await read('odt', {'content.xml':xml})).text, '');
  }
});

test('the parser respects cancellation before and during a request', async () => {
  const file = {filename:'sample.docx', data:'eA=='};
  await assert.rejects(officeText(file,100,AbortSignal.abort()), {name:'AbortError'});
  const controller = new AbortController();
  const pending = officeText(file,100,controller.signal);
  controller.abort();
  await assert.rejects(pending, {name:'AbortError'});
});
