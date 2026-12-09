/**
 * Direct-response media: what one guarded public HTTP response is, decided
 * from its bytes.
 *
 * `readPublicMedia` is the reusable entry point for a host that needs the
 * image behind a public URL. `classifyResponseBody` is the single place where
 * a response body is typed and an image is validated; page extraction and
 * `readPublicMedia` both go through it, after the same `fetchPublicPage`.
 *
 * This module depends only on the URL guard, so importing it loads neither
 * the HTML parser nor a browser.
 */
import type { PageImage } from './types.js';
import { DEFAULT_MAX_RESPONSE_BYTES, UrlGuardOptions, fetchPublicPage } from './url-guard.js';

export const DEFAULT_MAX_IMAGE_BYTES = 5 * 1024 * 1024;
/** Longest accepted side, in pixels. WebP cannot exceed 16,383. */
export const DEFAULT_MAX_IMAGE_SIDE = 16384;
/** Largest accepted area, in pixels: 2^25, 128 MiB once decoded as RGBA. */
export const DEFAULT_MAX_IMAGE_PIXELS = 33554432;
export const DEFAULT_MEDIA_TIMEOUT_MS = 15000;

export type UnsupportedContentCode =
  /** Binary that is not a supported raster image. */
  | 'unsupported_binary'
  /** A supported image with more bytes than `maxImageBytes`. */
  | 'image_too_large'
  /** Supported magic, but no readable or non-zero dimensions in the header. */
  | 'image_malformed'
  /** A side above `maxImageSide` or an area above `maxImagePixels`. */
  | 'image_dimensions_exceeded'
  /** A valid image handed to an API that can only return text. */
  | 'image_without_text';

/** The response is not something this package can return as text or as an image. */
export class UnsupportedContentError extends Error {
  readonly code: UnsupportedContentCode;
  readonly url: string;
  readonly contentType: string | null;

  constructor(url: string, contentType: string | null, reason: string, code: UnsupportedContentCode = 'unsupported_binary') {
    super(`Unsupported content from ${url}: ${reason}`);
    this.name = 'UnsupportedContentError';
    this.code = code;
    this.url = url;
    this.contentType = contentType;
  }
}

/** Bounds on an image; an omitted bound takes its `DEFAULT_MAX_IMAGE_*` value. */
export interface ImageLimits {
  maxImageBytes?: number;
  maxImageSide?: number;
  maxImagePixels?: number;
}

export interface ImageDimensions {
  width: number;
  height: number;
}

function asBuffer(body: Uint8Array): Buffer {
  return Buffer.isBuffer(body) ? body : Buffer.from(body.buffer, body.byteOffset, body.byteLength);
}

/** A bound must be a positive whole number: a bad one fails loudly instead of disabling the check. */
function bound(value: number | undefined, fallback: number, name: string): number {
  if (value === undefined) return fallback;
  if (!Number.isSafeInteger(value) || value < 1) {
    throw new RangeError(`${name} must be a positive integer, received ${value}`);
  }
  return value;
}

/** Raster formats recognised by their leading bytes; a header alone is never trusted. */
export function sniffImageMimeType(body: Uint8Array): PageImage['mimeType'] | null {
  const bytes = asBuffer(body).subarray(0, 12);
  const ascii = bytes.toString('latin1');
  if (bytes.length >= 3 && bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff) return 'image/jpeg';
  if (ascii.startsWith('\x89PNG\r\n\x1a\n')) return 'image/png';
  if (ascii.startsWith('GIF87a') || ascii.startsWith('GIF89a')) return 'image/gif';
  if (ascii.startsWith('RIFF') && ascii.slice(8, 12) === 'WEBP') return 'image/webp';
  return null;
}

// Dimensions as each container declares them in its header. Nothing is
// decoded; every read is bounds-checked, and an unreadable header is null.
const DIMENSION_READERS: Record<PageImage['mimeType'], (bytes: Buffer) => ImageDimensions | null> = {
  'image/jpeg': (bytes) => {
    // Walk the marker segments to the first frame header (SOFn).
    for (let at = 2; at + 9 <= bytes.length;) {
      if (bytes[at] !== 0xff) return null;
      const marker = bytes[at + 1];
      if (marker === 0xff) { at++; continue; } // fill byte
      if (marker === 0x01 || (marker >= 0xd0 && marker <= 0xd8)) { at += 2; continue; } // no payload
      if (marker >= 0xc0 && marker <= 0xcf && marker !== 0xc4 && marker !== 0xc8 && marker !== 0xcc) {
        return { width: bytes.readUInt16BE(at + 7), height: bytes.readUInt16BE(at + 5) };
      }
      if (marker === 0xd9 || marker === 0xda) return null; // image data before any frame header
      const length = bytes.readUInt16BE(at + 2);
      if (length < 2) return null;
      at += 2 + length;
    }
    return null;
  },
  'image/png': (bytes) => (
    bytes.length >= 24 && bytes.readUInt32BE(8) === 13 && bytes.toString('latin1', 12, 16) === 'IHDR'
      ? { width: bytes.readUInt32BE(16), height: bytes.readUInt32BE(20) }
      : null
  ),
  'image/gif': (bytes) => (
    bytes.length >= 10 ? { width: bytes.readUInt16LE(6), height: bytes.readUInt16LE(8) } : null
  ),
  'image/webp': (bytes) => {
    if (bytes.length < 30) return null;
    const chunk = bytes.toString('latin1', 12, 16);
    if (chunk === 'VP8X') {
      return { width: bytes.readUIntLE(24, 3) + 1, height: bytes.readUIntLE(27, 3) + 1 };
    }
    if (chunk === 'VP8 ') {
      if (bytes[23] !== 0x9d || bytes[24] !== 0x01 || bytes[25] !== 0x2a) return null;
      return { width: bytes.readUInt16LE(26) & 0x3fff, height: bytes.readUInt16LE(28) & 0x3fff };
    }
    if (chunk !== 'VP8L' || bytes[20] !== 0x2f) return null;
    const bits = bytes.readUInt32LE(21);
    return { width: (bits & 0x3fff) + 1, height: ((bits >>> 14) & 0x3fff) + 1 };
  },
};

/**
 * Pixel dimensions declared by a supported raster image, or null when the
 * bytes are not one or its header cannot be read. The values are the file's
 * own claim, suitable for refusing an image, not proof of what it decodes to.
 */
export function readImageDimensions(body: Uint8Array): ImageDimensions | null {
  const bytes = asBuffer(body);
  const mimeType = sniffImageMimeType(bytes);
  return mimeType ? DIMENSION_READERS[mimeType](bytes) : null;
}

function mediaType(contentType: unknown): string | null {
  if (typeof contentType !== 'string') return null;
  return contentType.split(';')[0].trim().toLowerCase() || null;
}

function resolveImageLimits(limits: ImageLimits): Required<ImageLimits> {
  return {
    maxImageBytes: bound(limits.maxImageBytes, DEFAULT_MAX_IMAGE_BYTES, 'maxImageBytes'),
    maxImageSide: bound(limits.maxImageSide, DEFAULT_MAX_IMAGE_SIDE, 'maxImageSide'),
    maxImagePixels: bound(limits.maxImagePixels, DEFAULT_MAX_IMAGE_PIXELS, 'maxImagePixels'),
  };
}

function validatedImage(
  url: string,
  contentType: string | null,
  bytes: Buffer,
  mimeType: PageImage['mimeType'],
  limits: ImageLimits,
): PageImage {
  const { maxImageBytes, maxImageSide, maxImagePixels } = resolveImageLimits(limits);
  if (bytes.length > maxImageBytes) {
    throw new UnsupportedContentError(url, contentType, `${mimeType} image is ${bytes.length} bytes, above the ${maxImageBytes}-byte limit`, 'image_too_large');
  }
  const size = DIMENSION_READERS[mimeType](bytes);
  if (!size || size.width < 1 || size.height < 1) {
    throw new UnsupportedContentError(url, contentType, `${mimeType} image has no readable dimensions`, 'image_malformed');
  }
  const { width, height } = size;
  if (width > maxImageSide || height > maxImageSide) {
    throw new UnsupportedContentError(url, contentType, `${mimeType} image is ${width}x${height} pixels, above the ${maxImageSide}-pixel side limit`, 'image_dimensions_exceeded');
  }
  if (width * height > maxImagePixels) {
    throw new UnsupportedContentError(url, contentType, `${mimeType} image is ${width}x${height} pixels, above the ${maxImagePixels}-pixel area limit`, 'image_dimensions_exceeded');
  }
  return { data: bytes.toString('base64'), mimeType, bytes: bytes.length, width, height };
}

/**
 * Classify the bytes of one already-guarded HTTP response. A supported raster
 * image within *limits* becomes base64 image data with its measurements,
 * a textual body is decoded as UTF-8, and anything else is refused: binary is
 * never decoded as prose. *limits* may be a byte count, meaning `maxImageBytes`.
 */
export function classifyResponseBody(
  url: string,
  body: Uint8Array,
  contentTypeHeader: unknown,
  limits: number | ImageLimits = {},
): { text: string } | { image: PageImage } {
  const contentType = mediaType(contentTypeHeader);
  const bytes = asBuffer(body);
  const mimeType = sniffImageMimeType(bytes);
  if (mimeType) {
    const imageLimits = typeof limits === 'number' ? { maxImageBytes: limits } : limits;
    return { image: validatedImage(url, contentType, bytes, mimeType, imageLimits) };
  }
  const declaredTextual = contentType === null || /^text\/|html|xml|json|javascript/u.test(contentType);
  if (!declaredTextual || bytes.subarray(0, 4096).includes(0)) {
    throw new UnsupportedContentError(url, contentType, `${contentType ?? 'undeclared'} response is binary and not a supported image (JPEG, PNG, GIF or WebP)`);
  }
  const text = bytes.toString('utf8');
  return { text: text.charCodeAt(0) === 0xfeff ? text.slice(1) : text };
}

export interface ReadPublicMediaOptions extends ImageLimits {
  /** Cumulative HTTP deadline in milliseconds. DNS validation is separate. Default 15,000. */
  timeout?: number;
  /** `User-Agent` request header. Default: the package name. */
  userAgent?: string;
  /**
   * Transport ceiling in bytes for the response, whatever it turns out to be.
   * Default: the larger of `DEFAULT_MAX_RESPONSE_BYTES` and `maxImageBytes`.
   */
  maxResponseBytes?: number;
}

/**
 * Read the raster image served directly at a public URL.
 *
 * The URL is fetched once with `fetchPublicPage` — public-address pre-check,
 * pinned DNS lookup, per-hop redirect validation, bounded body — and typed by
 * `classifyResponseBody`:
 *
 * - a JPEG, PNG, GIF or WebP within the limits resolves to
 *   `{mimeType, data, bytes, width, height}`, `data` being base64 of the
 *   exact response bytes;
 * - ordinary page content (a textual body) resolves to `null`;
 * - everything else rejects with an error that carries a `code`:
 *   `BlockedUrlError` (`blocked_url`), `ResponseTooLargeError`
 *   (`response_too_large`), `UnsupportedContentError` (`image_too_large`,
 *   `image_malformed`, `image_dimensions_exceeded`, `unsupported_binary`),
 *   or the HTTP client's own error for a network failure, timeout or 4xx/5xx.
 *
 * *guard* overrides DNS resolution and address classification; like the
 * other guarded entry points it exists for tests, and production callers
 * omit it.
 */
export async function readPublicMedia(
  url: string,
  options: ReadPublicMediaOptions = {},
  guard: UrlGuardOptions = {},
): Promise<PageImage | null> {
  const timeout = bound(options.timeout, DEFAULT_MEDIA_TIMEOUT_MS, 'timeout');
  // Every bound is settled before anything is requested.
  const limits = resolveImageLimits(options);
  const maxResponseBytes = bound(options.maxResponseBytes, Math.max(DEFAULT_MAX_RESPONSE_BYTES, limits.maxImageBytes), 'maxResponseBytes');
  const response = await fetchPublicPage(url, {
    headers: {
      'Accept': 'image/webp,image/png,image/jpeg,image/gif,*/*;q=0.8',
      'User-Agent': options.userAgent ?? 'openagent-web-search-mcp',
    },
    timeout,
    // `timeout` bounds inactivity. The signal applies across the HTTP requests.
    signal: AbortSignal.timeout(timeout),
    responseType: 'arraybuffer',
    maxContentLength: maxResponseBytes,
    validateStatus: (status: number) => status < 400,
  }, guard);
  const body = classifyResponseBody(url, response.data, response.headers['content-type'], limits);
  return 'image' in body ? body.image : null;
}
