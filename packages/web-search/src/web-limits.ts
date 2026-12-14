/** A single deadline covers queue admission, HTTP, redirects and any rendering. */
export function deadline(signal?: AbortSignal, timeout = webLimit('OPENAGENT_WEB_TIMEOUT_MS', 15000)): AbortSignal {
  if (!Number.isSafeInteger(timeout) || timeout < 1 || timeout > 2_147_483_647) {
    throw new RangeError('Invalid web timeout');
  }
  const timer = AbortSignal.timeout(timeout);
  return signal ? AbortSignal.any([signal, timer]) : timer;
}

export function webLimit(name: string, fallback: number): number {
  const limit = Number(process.env[name]);
  return Number.isSafeInteger(limit) && limit > 0 ? limit : fallback;
}

/** A cancelled waiter never starts a queued job. Active jobs perform their own cleanup. */
export class Slots {
  private readonly waiting = new Set<() => void>();

  constructor(private available: number) {}

  async run<T>(signal: AbortSignal, operation: () => Promise<T>): Promise<T> {
    signal.throwIfAborted();
    if (this.available > 0) {
      this.available--;
    } else {
      if (this.waiting.size >= 64) throw new Error('Web capacity exhausted');
      await new Promise<void>((resolve, reject) => {
        const admit = () => {
          this.waiting.delete(admit);
          signal.removeEventListener('abort', cancel);
          resolve();
        };
        const cancel = () => {
          this.waiting.delete(admit);
          reject(signal.reason);
        };
        this.waiting.add(admit);
        signal.addEventListener('abort', cancel, { once: true });
      });
    }
    try {
      signal.throwIfAborted();
      return await operation();
    } finally {
      const next = this.waiting.values().next().value;
      if (next) next();
      else this.available++;
    }
  }
}
