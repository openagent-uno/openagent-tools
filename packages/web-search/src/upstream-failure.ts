import { isAxiosError } from 'axios';

const categories = [
  'dns', 'tls', 'transport', 'timeout',
  'http_refused', 'http_throttled', 'http_client', 'http_server', 'http_unexpected', 'other',
] as const;
export type UpstreamFailure = typeof categories[number];

export class UpstreamStatusError extends Error {
  constructor(readonly status: number) {
    super('Search provider unavailable');
  }
}

export function isUpstreamFailure(value: unknown): value is UpstreamFailure {
  return categories.some(category => value === category);
}

const dns = new Set(['ENOTFOUND', 'EAI_AGAIN', 'ENODATA', 'EAI_FAIL', 'EAI_NONAME']);
const tls = new Set([
  'CERT_HAS_EXPIRED', 'CERT_NOT_YET_VALID', 'DEPTH_ZERO_SELF_SIGNED_CERT',
  'SELF_SIGNED_CERT_IN_CHAIN', 'UNABLE_TO_GET_ISSUER_CERT',
  'UNABLE_TO_GET_ISSUER_CERT_LOCALLY', 'UNABLE_TO_VERIFY_LEAF_SIGNATURE',
]);
const transport = new Set([
  'ECONNREFUSED', 'ECONNRESET', 'EHOSTUNREACH', 'ENETDOWN', 'ENETUNREACH',
  'EPIPE', 'UND_ERR_CONNECT', 'UND_ERR_SOCKET',
]);
const timeout = new Set([
  'ECONNABORTED', 'ETIMEDOUT', 'ESOCKETTIMEDOUT', 'UND_ERR_CONNECT_TIMEOUT',
  'UND_ERR_HEADERS_TIMEOUT', 'UND_ERR_BODY_TIMEOUT',
]);

/** Return a fixed category for private metrics. Error text, addresses,
 * headers, request configuration and response bodies stay at the source. */
export function upstreamFailure(initial: unknown): UpstreamFailure {
  let error = initial;
  // Some HTTP transports wrap a socket error in a transport-specific error.
  for (let depth = 0; depth < 3 && error && typeof error === 'object'; depth++) {
    const item = error as { name?: string; code?: string; cause?: unknown };
    const status = error instanceof UpstreamStatusError ? error.status
      : isAxiosError(error) ? error.response?.status : undefined;
    if (status === 429) return 'http_throttled';
    if (status === 401 || status === 403 || status === 451) return 'http_refused';
    if (status !== undefined && status >= 500 && status < 600) return 'http_server';
    if (status !== undefined && status >= 400 && status < 500) return 'http_client';
    if (status !== undefined && status >= 100 && status < 400) return 'http_unexpected';
    if (item.name === 'TimeoutError') return 'timeout';
    if (typeof item.code === 'string') {
      if (dns.has(item.code)) return 'dns';
      if (tls.has(item.code) || item.code.startsWith('ERR_TLS_') || item.code.startsWith('ERR_SSL_')) return 'tls';
      if (timeout.has(item.code)) return 'timeout';
      if (transport.has(item.code)) return 'transport';
    }
    error = item.cause;
  }
  return 'other';
}
