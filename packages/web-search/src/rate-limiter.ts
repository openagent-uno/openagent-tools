import { Slots } from './web-limits.js';

export class RateLimiter {
  private readonly slots = new Slots(5);
  private requestCount: number = 0;
  private lastResetTime: number = Date.now();
  private readonly maxRequestsPerMinute: number;
  private readonly resetIntervalMs: number = 60000; // 1 minute

  constructor(maxRequestsPerMinute: number = 10) {
    this.maxRequestsPerMinute = maxRequestsPerMinute;
  }

  async execute<T>(fn: () => Promise<T>, signal = new AbortController().signal): Promise<T> {
    signal.throwIfAborted();
    // Check if we need to reset the counter
    const now = Date.now();
    if (now - this.lastResetTime >= this.resetIntervalMs) {
      this.requestCount = 0;
      this.lastResetTime = now;
    }

    // Check rate limit
    if (this.requestCount >= this.maxRequestsPerMinute) {
      const waitTime = this.resetIntervalMs - (now - this.lastResetTime);
      const error = new Error(`Rate limit exceeded. Please wait ${Math.ceil(waitTime / 1000)} seconds.`);
      throw Object.assign(error, { code: 'web_search_quota' });
    }

    // Reserve at admission, before a burst of callers can all pass the check.
    this.requestCount++;
    return this.slots.run(signal, fn);
  }

  getStatus(): { requestCount: number; maxRequests: number; resetTime: number } {
    return {
      requestCount: this.requestCount,
      maxRequests: this.maxRequestsPerMinute,
      resetTime: this.lastResetTime + this.resetIntervalMs,
    };
  }
}
