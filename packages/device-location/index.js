import { randomUUID } from 'node:crypto';
import spec from './src/openagent_device_location/tool.json' with {type: 'json'};

export const locationTool = spec;

export function validLocation(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value) ||
      Object.keys(value).sort().join(',') !== 'accuracy,capturedAt,latitude,longitude') return false;
  const {latitude, longitude, accuracy, capturedAt} = value;
  if (!Number.isSafeInteger(capturedAt)) return false;
  const age = Date.now() - capturedAt;
  return Number.isFinite(latitude) && Math.abs(latitude) <= 90 &&
    Number.isFinite(longitude) && Math.abs(longitude) <= 180 &&
    Number.isFinite(accuracy) && accuracy >= 0 && accuracy <= 100000 &&
    age >= -15000 && age <= 120000;
}

export function normalizeLocation(value) {
  if (!validLocation(value)) return undefined;
  const degrees = x => Math.floor(x * 1000 + 0.5) / 1000;
  return {latitude: degrees(value.latitude), longitude: degrees(value.longitude),
    accuracy: Math.max(100, Math.ceil(value.accuracy)), capturedAt: value.capturedAt};
}

export async function deviceLocation(args, {read}) {
  if (!args || typeof args !== 'object' || Array.isArray(args) || Object.keys(args).length)
    throw new TypeError('Expected no arguments');
  const sample = normalizeLocation(await read());
  return sample ? {status: 'available', ...sample}
    : {status: 'not_shared', message: 'Device location is unavailable. Ask the user for a city or area.'};
}

// Authenticated transports supply the same verified [actor, session, run, ...]
// on both sides. No request exists until the agent invokes the tool.
function scopedKey(parts) {
  if (!Array.isArray(parts) || parts.length < 3 || parts.some(s => typeof s !== 'string' || !s || s.length > 1024))
    throw new TypeError('Expected a verified principal, session and turn');
  return JSON.stringify(parts);
}

export class LocationRequests {
  #entries = new Map();
  #waitMs;

  constructor(waitMs = 25000) {
    if (!Number.isInteger(waitMs) || waitMs < 1 || waitMs > 25000) throw new TypeError('Invalid timeout');
    this.#waitMs = waitMs;
  }

  async request(key) {
    const id = scopedKey(key);
    let entry = this.#entries.get(id);
    if (!entry) {
      if (this.#entries.size >= 4096) return null;
      const requestId = randomUUID(), expiresAt = Date.now() + this.#waitMs;
      let finish;
      const promise = new Promise(resolve => { finish = resolve; });
      const timer = setTimeout(() => this.cancel(key), this.#waitMs);
      timer.unref?.();
      entry = {requestId, expiresAt, promise, finish, timer};
      this.#entries.set(id,entry);
      // Keep a short deduplication window, including denials and timeouts.
      const expiry = setTimeout(() => this.#entries.delete(id), 120000);
      expiry.unref?.();
    }
    const sample = await entry.promise;
    return normalizeLocation(sample) ?? null;
  }

  pending(key) {
    const entry = this.#entries.get(scopedKey(key));
    if (!entry?.finish || entry.expiresAt <= Date.now()) return null;
    return {requestId:entry.requestId, expiresAt:entry.expiresAt};
  }

  respond(key, requestId, position) {
    const entry = this.#entries.get(scopedKey(key));
    if (!entry?.finish || entry.requestId !== requestId || entry.expiresAt <= Date.now()) return false;
    const point = position === null ? null : normalizeLocation(position);
    if (point === undefined || (point && point.capturedAt < entry.expiresAt - this.#waitMs - 60000)) return false;
    clearTimeout(entry.timer);
    entry.finish(point);
    entry.finish = null;
    return true;
  }

  cancel(key) {
    const entry = this.#entries.get(scopedKey(key));
    if (!entry?.finish) return;
    clearTimeout(entry.timer);
    entry.finish(null);
    entry.finish = null;
  }
}
