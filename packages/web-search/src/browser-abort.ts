// Detach a cancelled caller from work that cannot be stopped safely (DNS or
// a shared browser launch). The owner still drains the underlying promise.
export async function abortable<T>(pending: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return pending;
  let cancel!: () => void;
  const aborted = new Promise<never>((_, reject) => {
    cancel = () => reject(signal.reason);
    signal.addEventListener('abort', cancel, { once: true });
  });
  try {
    if (signal.aborted) cancel();
    return await Promise.race([pending, aborted]);
  } finally {
    signal.removeEventListener('abort', cancel);
  }
}
