import { chromium, firefox, webkit, type Browser } from 'playwright';
import { resolveChromiumExecutable } from './browser-executable.js';
import { browserEgress } from './browser-network.js';
import type { UrlGuardOptions } from './url-guard.js';

interface PoolOptions {
  urlGuard?: UrlGuardOptions;
  idleMs?: number;
  interactive?: boolean;
  timeoutMs?: number;
}

export class BrowserPool {
  private readonly browsers = new Map<string, Browser>();
  private readonly launches = new Map<string, Promise<Browser>>();
  private readonly browserTypes: string[];
  private readonly headless: boolean;
  private network?: ReturnType<typeof browserEgress>;
  private idle?: NodeJS.Timeout;
  private closing: Promise<void> | null = null;
  private currentBrowserIndex = 0;
  private lastUsedBrowserType = '';

  constructor(private readonly options: PoolOptions = {}) {
    this.headless = options.interactive || process.env.BROWSER_HEADLESS !== 'false';
    const types = (process.env.BROWSER_TYPES || 'chromium').split(',').map(type => type.trim());
    const maximum = Math.max(1, Number.parseInt(process.env.MAX_BROWSERS || '3', 10) || 3);
    // Bound the rotation up front. Evicting the oldest process on launch
    // could terminate another caller's active context.
    this.browserTypes = options.interactive ? ['chromium'] : [...new Set(types)].slice(0, maximum);
  }

  private scheduleIdleShutdown() {
    clearTimeout(this.idle);
    this.idle = setTimeout(() => {
      const active = [...this.browsers.values()].some(browser => browser.contexts().length);
      if (active || this.launches.size) this.scheduleIdleShutdown();
      else void this.closeAll();
    }, this.options.idleMs ?? 60_000);
    this.idle.unref();
  }

  async getBrowser(): Promise<Browser> {
    if (this.closing) await this.closing;
    this.scheduleIdleShutdown();
    const browserType = this.browserTypes[this.currentBrowserIndex++ % this.browserTypes.length];
    this.lastUsedBrowserType = browserType;
    const pending = this.launches.get(browserType);
    if (pending) return pending;
    const previous = this.browsers.get(browserType);
    if (previous?.isConnected()) return previous;
    const launch = this.launchBrowser(browserType, previous);
    this.launches.set(browserType, launch);
    try {
      return await launch;
    } finally {
      this.launches.delete(browserType);
    }
  }

  private async launchBrowser(browserType: string, previous?: Browser) {
    this.browsers.delete(browserType);
    await previous?.close().catch(() => {});
    this.network ??= browserEgress(this.options.urlGuard ?? {});
    const { server } = await this.network;
    const settings = {
      headless: this.headless,
      // Never pass provider or service credentials to a child browser process.
      env: Object.fromEntries(Object.entries(process.env).filter(([key]) =>
        ['PATH', 'HOME', 'TMPDIR', 'LANG', 'DISPLAY', 'XAUTHORITY', 'SYSTEMROOT', 'TEMP', 'TMP'].includes(key))),
      proxy: { server, bypass: '<-loopback>' },
      timeout: this.options.timeoutMs,
    };
    let browser: Browser;
    if (browserType === 'firefox') {
      browser = await firefox.launch(settings);
    } else if (browserType === 'webkit') {
      browser = await webkit.launch(settings);
    } else {
      browser = await chromium.launch({
        ...settings,
        executablePath: resolveChromiumExecutable(),
        chromiumSandbox: true,
        args: [
          '--disable-quic',
          '--force-webrtc-ip-handling-policy=disable_non_proxied_udp',
          '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
        ],
      });
    }
    this.browsers.set(browserType, browser);
    return browser;
  }

  async closeAll(): Promise<void> {
    if (this.closing) return this.closing;
    clearTimeout(this.idle);
    this.closing = (async () => {
      await Promise.allSettled([...this.launches.values()]);
      await Promise.allSettled([...this.browsers.values()].map(browser => browser.close()));
      this.browsers.clear();
      await this.network?.then(proxy => proxy.close(), () => {});
      this.network = undefined;
    })();
    try { await this.closing; } finally { this.closing = null; }
  }

  getLastUsedBrowserType(): string {
    return this.lastUsedBrowserType;
  }
}
