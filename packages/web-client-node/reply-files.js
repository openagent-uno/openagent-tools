'use strict';

const { createHash, randomUUID } = require('node:crypto');

const formats = new Map([
  ['application/pdf', ['pdf', [Buffer.from('%PDF-')]]],
  ['image/png', ['png', [Buffer.from('89504e470d0a1a0a', 'hex')]]],
  ['image/jpeg', ['jpg', [Buffer.from('ffd8ff', 'hex')]]],
  ['image/gif', ['gif', [Buffer.from('GIF87a'), Buffer.from('GIF89a')]]],
  ['image/webp', ['webp', [Buffer.from('RIFF')]]],
  ...['wordprocessingml.document', 'spreadsheetml.sheet', 'presentationml.presentation'].map((type, i) =>
    ['application/vnd.openxmlformats-officedocument.' + type, [['docx','xlsx','pptx'][i], [Buffer.from('504b0304', 'hex')]]]),
]);

// One instance belongs to one authorized turn. Only accept attachments from
// the guarded read response. A handle is neither a URL nor a transport grant.
function createWebReplyFiles() {
  const files = new Map();
  let total = 0;
  return {
    admit(attachment) {
      const { mimeType, data, filename } = attachment ?? {};
      const format = formats.get(mimeType);
      if (!format || typeof data !== 'string' || !data || data.length > 13981016) return;
      const bytes = Buffer.from(data, 'base64');
      if (!bytes.length || bytes.length > 10 * 1024 * 1024 || bytes.toString('base64') !== data) return;
      const [extension, signatures] = format;
      if (!signatures.some(sig => bytes.subarray(0, sig.length).equals(sig))) return;
      if (extension === 'webp' && bytes.toString('ascii', 8, 12) !== 'WEBP') return;
      const sha256 = createHash('sha256').update(bytes).digest('hex');
      for (const file of files.values()) if (file.sha256 === sha256 && file.mediaType === mimeType) return file.ref;
      if (files.size >= 4 || total + bytes.length > 20 * 1024 * 1024) return;
      // Never use remote paths, control characters, hidden suffixes or markup.
      const stem = typeof filename === 'string' && filename.length <= 200 &&
        /^[\p{L}\p{N} _()-]+\.[a-zA-Z0-9]+$/u.test(filename) ? filename.split('.')[0].trim().slice(0, 90) : '';
      const name = (stem || (mimeType.startsWith('image/') ? 'image' : 'document')) + '.' + extension;
      const id = 'web-' + randomUUID();
      const ref = Object.freeze({ id, name, mediaType: mimeType, size: bytes.length });
      files.set(id, { ref, bytes, sha256, mediaType: mimeType });
      total += bytes.length;
      return ref;
    },
    resolve(id) {
      const file = files.get(id);
      if (file) return { ...file.ref, sha256: file.sha256, bytes: Buffer.from(file.bytes) };
    }
  };
}

exports.createWebReplyFiles = createWebReplyFiles;
