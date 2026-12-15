import {documentFilename} from './document.js';
import {UnsupportedContentError} from './public-media.js';
import type {WebAttachment} from './types.js';
import {ResponseTooLargeError} from './url-guard.js';
import {webLimit} from './web-limits.js';

const bitrates = [
  [0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160],
  [0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320],
];

// Only MPEG Layer III framed data. Skip a bounded ID3v2 tag and an optional ID3v1 trailer.
function mp3(bytes: Buffer): boolean {
  let offset = 0;
  if (bytes.toString('latin1', 0, 3) === 'ID3') {
    const tag = bytes.subarray(6, 10);
    if (tag.length !== 4 || tag.some(b => b > 127)) return false;
    offset = 10 + tag.reduce((n, b) => n * 128 + b, 0);
  }
  let frames = 0;
  while (offset < bytes.length) {
    if (bytes.length - offset === 128 && bytes.toString('latin1', offset, offset + 3) === 'TAG') break;
    if (bytes.length - offset < 4 || bytes[offset] !== 0xff || (bytes[offset + 1] & 0xe6) !== 0xe2) return false;
    const version = (bytes[offset + 1] >> 3) & 3;
    const settings = bytes[offset + 2];
    const rate = [44100, 48000, 32000][(settings >> 2) & 3] / (version === 3 ? 1 : version === 2 ? 2 : 4);
    const bitrate = bitrates[version === 3 ? 1 : 0][settings >> 4];
    if (version === 1 || !rate || !bitrate) return false;
    offset += Math.floor((version === 3 ? 144000 : 72000) * bitrate / rate) + ((settings >> 1) & 1);
    if (offset > bytes.length) return false;
    frames++;
  }
  return frames >= 2;
}

// Inspect only container boundaries and the handler type. No codec execution,
// external references, decompression or recursion into arbitrary user data.
function mp4(bytes: Buffer): boolean {
  let media = false, video = false, count = 0;
  if (bytes.toString('latin1', 4, 8) !== 'ftyp') return false;
  const path = ['moov','trak','mdia'];
  function scan(offset: number, end: number, depth: number): boolean {
    while (offset < end) {
      if (++count > 4096 || end - offset < 8) return false;
      const size = bytes.readUInt32BE(offset);
      const kind = bytes.toString('latin1', offset + 4, offset + 8);
      const start = offset + 8;
      const next = size === 0 ? end : offset + size;
      if (next < start || next > end) return false;
      if (!offset && (size < 16 || size % 4 !== 0)) return false;
      if (depth === 0 && kind === 'mdat' && next > start) media = true;
      if (depth === path.length && kind === 'hdlr' && next >= start + 12 &&
          bytes.toString('latin1', start + 8, start + 12) === 'vide') video = true;
      if (kind === path[depth] && !scan(start, next, depth + 1)) return false;
      offset = next;
    }
    return true;
  }
  return scan(0, bytes.length, 0) && media && video;
}

export function streamAttachment(url: string, bytes: Buffer, type: string): WebAttachment | undefined {
  const declared = type.split(';', 1)[0].trim().toLowerCase();
  const byName = !declared || declared === 'application/octet-stream';
  const mimeType = byName ? ({'.mp3':'audio/mpeg', '.mp4':'video/mp4'} as Record<string,string>)[
    new URL(url).pathname.slice(-4).toLowerCase()] : declared;
  if (mimeType !== 'audio/mpeg' && mimeType !== 'video/mp4') return undefined;
  const limit = Math.min(10 * 1024 * 1024, webLimit('MAX_AUDIO_VIDEO_BYTES', 10 * 1024 * 1024));
  if (bytes.length > limit) throw new ResponseTooLargeError(url, limit);
  const audio = mimeType === 'audio/mpeg';
  if (!(audio ? mp3(bytes) : mp4(bytes))) {
    throw new UnsupportedContentError(url, mimeType, 'Malformed or unsupported media');
  }
  return {mimeType, filename:documentFilename(url, audio ? 'mp3' : 'mp4'), data:bytes.toString('base64')};
}
