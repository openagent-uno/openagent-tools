// Synthetic response bodies for MIME handling tests. Each image is a minimal
// 1x1 file kept as base64 so the fixture stays reviewable text.
const b64 = text => Buffer.from(text, 'base64');

export const images = {
  'image/jpeg': b64('/9j/4AAQSkZJRgABAQEASABIAAD/2wBDAP//////////////////////////////////////////////////////////////////////////////////////wgALCAABAAEBAREA/8QAFBABAAAAAAAAAAAAAAAAAAAAAP/aAAgBAQABPxA='),
  'image/png': b64('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=='),
  'image/gif': b64('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7'),
  'image/webp': b64('UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=='),
};

// The start of a PNG declaring the given dimensions: signature plus IHDR
// fields. Limits are checked against the header, so no pixel data follows.
export function pngHeader(width, height) {
  const bytes = Buffer.alloc(33);
  Buffer.from('89504e470d0a1a0a0000000d49484452', 'hex').copy(bytes);
  bytes.writeUInt32BE(width, 16);
  bytes.writeUInt32BE(height, 20);
  bytes.set([8, 6, 0, 0, 0], 24);
  return bytes;
}

// Binary that is not a supported image: a PDF header followed by NUL-bearing bytes.
export const unsupportedBinary = Buffer.concat([Buffer.from('%PDF-1.7\n'), Buffer.from([0, 255, 254, 0, 128, 129])]);

export const htmlPage = '<html><head><title>Reserved Domains</title></head><body><main><h1>Reserved Domains</h1><p>Certain domains are set aside for policy or technical purposes. Example domains remain available for documentation. This fixture requires no external network or model.</p></main></body></html>';
