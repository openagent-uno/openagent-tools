import assert from 'node:assert/strict';
import { once } from 'node:events';
import { createServer } from 'node:http';
import test from 'node:test';
import { crc32 } from 'node:zlib';
import { WebTools } from '../dist/web.js';
import { EnhancedContentExtractor } from '../dist/enhanced-content-extractor.js';

// A tiny stored ZIP with a single document entry. No external archive utility.
function archive(part) {
  const name = Buffer.from(part);
  const xml = Buffer.from('<document>Example</document>');
  const header = Buffer.alloc(30);
  header.writeUInt32LE(0x04034b50);
  header.writeUInt16LE(20, 4);
  header.writeUInt32LE(crc32(xml), 14);
  header.writeUInt32LE(xml.length, 18);
  header.writeUInt32LE(xml.length, 22);
  header.writeUInt16LE(name.length, 26);
  const central = Buffer.alloc(46);
  central.writeUInt32LE(0x02014b50);
  central.writeUInt16LE(20, 4);
  header.copy(central, 6, 4);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length + name.length, 12);
  end.writeUInt32LE(header.length + name.length + xml.length, 16);
  return Buffer.concat([header, name, xml, central, name, end]);
}

test('web reads preserve bounded office files and never unpack them as HTML or generic ZIPs', async t => {
  const documents = [
    ['docx', 'word/document.xml', 'application/vnd.openxmlformats-officedocument.wordprocessingml.document'],
    ['xlsx', 'xl/workbook.xml', 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'],
    ['pptx', 'ppt/presentation.xml', 'application/vnd.openxmlformats-officedocument.presentationml.presentation'],
    ['odt', 'content.xml', 'application/vnd.oasis.opendocument.text'],
    ['ods', 'content.xml', 'application/vnd.oasis.opendocument.spreadsheet'],
    ['odp', 'content.xml', 'application/vnd.oasis.opendocument.presentation'],
  ];
  let bytes, type;
  const server = createServer((_, res) => res.writeHead(200, { 'Content-Type': type }).end(bytes));
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const base = 'http://127.0.0.1:' + server.address().port;
  const local = { isBlockedAddress: address => address !== '127.0.0.1' };
  const tools = new WebTools(local);
  const extractor = new EnhancedContentExtractor(local);
  t.after(async () => {
    server.closeAllConnections();
    server.close();
    await Promise.all([tools.close(), extractor.closeAll()]);
  });
  for (const [ext, part, mimeType] of documents) {
    bytes = archive(part);
    type = 'application/octet-stream';
    const filename = 'test.' + ext;
    const page = await tools.read({ url: base + '/' + filename });
    assert.equal(page.text, '');
    assert.deepEqual(page.attachment, { filename, mimeType, data: bytes.toString('base64') });
    type = mimeType;
    const byMime = await tools.read({ url: base + '/file?query=secret' });
    assert.equal(byMime.attachment.filename, 'document.' + ext);
    assert.equal(byMime.attachment.data, page.attachment.data);
  }
  const url = base + '/test.odp';
  await assert.rejects(extractor.extractContent({ url }), { code: 'unsupported_binary' });
  const previous = process.env.MAX_OFFICE_BYTES;
  try {
    process.env.MAX_OFFICE_BYTES = String(bytes.length - 1);
    await assert.rejects(tools.read({ url }), { code: 'response_too_large' });
  } finally {
    if (previous === undefined) delete process.env.MAX_OFFICE_BYTES;
    else process.env.MAX_OFFICE_BYTES = previous;
  }
  type = 'application/octet-stream';
  await assert.rejects(tools.read({ url: base + '/unknown.zip' }), { code: 'unsupported_binary' });
  for (bytes of [bytes.subarray(0, -22), archive('unrelated.xml'), Buffer.from('only text')]) {
    await assert.rejects(tools.read({ url }), { code: 'unsupported_binary' });
  }
});
