import type { Page } from 'playwright';
import type { BrowserPool } from './browser-pool.js';
import { abortable } from './browser-abort.js';

/** Each read gets fresh cookies and storage. Closing the context interrupts
 * all in-flight Playwright waits without disturbing other jobs in the pool. */
export async function withPage<T>(
  pool: BrowserPool,
  signal: AbortSignal,
  operation: (page: Page) => Promise<T>,
  locale?: string,
): Promise<T> {
  signal.throwIfAborted();
  const browser = await abortable(pool.getBrowser(), signal);
  signal.throwIfAborted();
  const context = await browser.newContext({ locale, serviceWorkers: 'block', acceptDownloads: false });
  let closing: Promise<void> | undefined;
  const close = () => closing ??= context.close().catch(() => {});
  signal.addEventListener('abort', close, { once: true });
  try {
    signal.throwIfAborted();
    const result = await operation(await context.newPage());
    signal.throwIfAborted();
    return result;
  } catch (error) {
    signal.throwIfAborted();
    throw error;
  } finally {
    signal.removeEventListener('abort', close);
    await close();
  }
}
