import { randomUUID } from 'node:crypto';
import type { BrowserContext, ElementHandle, Page } from 'playwright';
import { z } from 'zod';
import { BrowserPool } from './browser-pool.js';
import { assertPublicHttpUrl, BlockedUrlError, type UrlGuardOptions } from './url-guard.js';

const ref = z.string().uuid();
export const browserArgsSchema = z.discriminatedUnion('action', [
  z.strictObject({ action: z.literal('open'), url: z.string().min(1).max(4096) }),
  z.strictObject({ action: z.enum(['read', 'screenshot', 'takeover', 'resume', 'close']) }),
  z.strictObject({ action: z.literal('click'), ref }),
  z.strictObject({ action: z.enum(['fill', 'select']), ref, value: z.string().max(1024) }),
  z.strictObject({ action: z.literal('scroll'), direction: z.enum(['up', 'down']) }),
]);
export type BrowserArgs = z.infer<typeof browserArgsSchema>;
type BrowserElement = {
  ref: string, role: string, name: string, options?: Array<{label: string, value: string}>,
};

export interface BrowserView {
  state: 'ready' | 'takeover' | 'closed';
  url?: string;
  title?: string;
  text?: string;
  elements?: BrowserElement[];
  image?: { mimeType: 'image/jpeg', data: string };
}

interface Options {
  maxSessions?: number;
  maxSessionsPerUser?: number;
  idleMs?: number;
  timeoutMs?: number;
  urlGuard?: UrlGuardOptions;
}

class BrowserFailure extends Error {
  constructor(readonly code: string) {
    super(code);
  }
}

interface Session {
  user: string;
  pool: BrowserPool;
  context?: BrowserContext;
  page?: Page;
  elements: Map<string, ElementHandle<HTMLElement>>;
  takeover: boolean;
  approvedOrigin?: string;
  expiresAt: number;
  idle?: NodeJS.Timeout;
  pending?: Promise<BrowserView>;
  retiring?: Promise<void>;
}

const protectedFields = [
  'input[type=password]', 'input[autocomplete=username]',
  'input[autocomplete=current-password]', 'input[autocomplete=new-password]',
  'input[autocomplete=one-time-code]', 'input[autocomplete^=cc-]',
].map(selector => selector + ':visible').join(',');

async function clearRefs(session: Session) {
  const handles = [...session.elements.values()];
  session.elements.clear();
  await Promise.allSettled(handles.map(handle => handle.dispose()));
}

// Keep actual element handles in the worker. A changed document cannot
// inherit a previous reference, even when the same selectors still match.
async function controls(session: Session, page: Page, operator: boolean) {
  const nodes = await page.evaluateHandle(() => {
    const visible: HTMLElement[] = [];
    const candidates = document.querySelectorAll<HTMLElement>(
      'button, a[href], [role=button], input:not([type=hidden]):not([type=file]), select, textarea',
    );
    for (const candidate of candidates) {
      const rect = candidate.getBoundingClientRect();
      if (rect.width && rect.height && rect.bottom >= 0 && rect.top < innerHeight) visible.push(candidate);
      if (visible.length === 40) break;
    }
    return visible;
  });
  try {
    const entries = await nodes.getProperties();
    const result: BrowserElement[] = [];
    for (const handle of entries.values()) {
      const element = handle.asElement() as ElementHandle<HTMLElement> | null;
      if (!element) continue;
      const id = randomUUID();
      session.elements.set(id, element);
      const info = await element.evaluate((node, includeOptions) => {
        // Native input types win over ARIA. A password must never render as ordinary text.
        const role = node instanceof HTMLInputElement ? node.type :
          node instanceof HTMLSelectElement || node instanceof HTMLTextAreaElement ? node.localName :
            node.getAttribute('role') || node.localName;
        const label = 'labels' in node ? (node as HTMLInputElement).labels?.[0]?.innerText : '';
        const caption = node.matches('button,a,[role=button]') ? node.innerText : '';
        const name = node.getAttribute('aria-label') || label || node.getAttribute('placeholder') || caption || role;
        const control: Omit<BrowserElement, 'ref'> = { role: role.slice(0, 40), name: name.trim().slice(0, 120) };
        if (includeOptions && node instanceof HTMLSelectElement) {
          control.options = [];
          for (const option of node.options) {
            if (!option.matches(':disabled') && option.value.length <= 1024) {
              control.options.push({label: option.label.slice(0, 120), value: option.value});
            }
            if (control.options.length === 40) break;
          }
        }
        return control;
      }, operator);
      result.push({ ref: id, ...info });
    }
    return result;
  } finally {
    await nodes.dispose();
  }
}

async function view(session: Session, page: Page, operator: boolean, screenshot = false): Promise<BrowserView> {
  if (!screenshot) await clearRefs(session);
  const url = new URL(page.url());
  if (!['https:', 'http:'].includes(url.protocol) || url.username || url.password) {
    throw new BrowserFailure('blocked_url');
  }
  if ((session.approvedOrigin && session.approvedOrigin !== url.origin) || await page.locator(protectedFields).count()) {
    session.takeover = true;
  }
  if (session.takeover && !operator) return { state: 'takeover' };
  const result: BrowserView = {
    state: session.takeover ? 'takeover' : 'ready',
    url: session.takeover || session.approvedOrigin ? url.origin : url.origin + url.pathname,
  };
  if (screenshot) {
    const jpeg = await page.screenshot({
      type: 'jpeg', quality: 65, mask: [page.locator('input, textarea, iframe, frame, [contenteditable]')],
    });
    result.image = { mimeType: 'image/jpeg', data: jpeg.toString('base64') };
    return result;
  }
  result.title = (await page.title()).slice(0, 256);
  result.text = await page.evaluate(() => {
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    let text = '';
    let node: Node | null;
    while (text.length < 8000 && (node = walker.nextNode())) {
      const parent = node.parentElement;
      if (!parent || parent.closest('input,textarea,script,style,noscript,[hidden],[contenteditable]')) continue;
      if (parent.getClientRects().length && getComputedStyle(parent).visibility === 'visible') {
        text += (node.textContent ?? '').trim().slice(0, 8000) + ' ';
      }
    }
    return text.trim().slice(0, 8000);
  });
  if (operator || !session.approvedOrigin) result.elements = await controls(session, page, operator);
  return result;
}

export class InteractiveBrowser {
  private readonly sessions = new Map<string, Session>();
  private readonly available: BrowserPool[] = [];
  private readonly stop = new AbortController();
  private readonly maxSessions: number;
  private readonly maxSessionsPerUser: number;
  private readonly idleMs: number;
  private readonly timeoutMs: number;

  constructor(private readonly options: Options = {}) {
    this.maxSessions = z.number().int().min(1).max(32).parse(options.maxSessions ?? 3);
    this.maxSessionsPerUser = z.number().int().min(1).max(32).parse(options.maxSessionsPerUser ?? 1);
    this.idleMs = z.number().int().min(1).max(900_000).parse(options.idleMs ?? 120_000);
    this.timeoutMs = z.number().int().min(1).max(60_000).parse(options.timeoutMs ?? 12_000);
  }

  async call(scope: string, input: BrowserArgs, signal?: AbortSignal, operator = false, user = scope): Promise<BrowserView> {
    if (!scope || typeof scope !== 'string' || !user || typeof user !== 'string' || typeof operator !== 'boolean') {
      throw new BrowserFailure('browser_scope');
    }
    if (this.stop.signal.aborted) throw new BrowserFailure('browser_closed');
    signal?.throwIfAborted();
    const parsed = browserArgsSchema.safeParse(input);
    if (!parsed.success) throw new BrowserFailure('browser_invalid');
    const args = parsed.data;
    if (operator && args.action === 'open') throw new BrowserFailure('browser_invalid');
    if (args.action === 'resume' && !operator) throw new BrowserFailure('browser_operator_required');
    let session = this.sessions.get(scope);
    if (session && session.user !== user) throw new BrowserFailure('browser_scope');
    if (session?.pending || session?.retiring) throw new BrowserFailure('browser_busy');
    if (session?.takeover && !operator) throw new BrowserFailure('browser_takeover');
    if (args.action === 'close') {
      if (session) await this.retire(scope, session);
      return { state: 'closed' };
    }
    if (!session) {
      if (args.action !== 'open') throw new BrowserFailure('browser_closed');
      if (this.sessions.size >= this.maxSessions) throw new BrowserFailure('browser_capacity');
      const count = [...this.sessions.values()].filter(current => current.user === user).length;
      if (count >= this.maxSessionsPerUser) throw new BrowserFailure('browser_user_capacity');
      session = {
        user,
        pool: this.available.pop() ?? new BrowserPool({
          interactive: true, urlGuard: this.options.urlGuard, timeoutMs: this.timeoutMs,
        }),
        elements: new Map(), takeover: false, expiresAt: Date.now() + 900_000,
      };
      this.sessions.set(scope, session);
    }
    if (operator && !session.takeover && args.action !== 'takeover') throw new BrowserFailure('browser_takeover');
    if (session.approvedOrigin && !operator && !['read', 'scroll', 'takeover'].includes(args.action)) {
      throw new BrowserFailure('browser_operator_required');
    }
    clearTimeout(session.idle);
    const remaining = Math.max(1, session.expiresAt - Date.now());
    const deadline = AbortSignal.timeout(Math.min(remaining, this.timeoutMs));
    const cancel = AbortSignal.any([deadline, this.stop.signal, ...(signal ? [signal] : [])]);
    const interrupt = () => void session.context?.close().catch(() => {});
    cancel.addEventListener('abort', interrupt, { once: true });
    try {
      session.pending = this.execute(session, args, operator, cancel);
      const result = await session.pending;
      cancel.throwIfAborted();
      return result;
    } catch (error) {
      if (!cancel.aborted && error instanceof BrowserFailure && error.code === 'browser_stale') throw error;
      await this.retire(scope, session);
      signal?.throwIfAborted();
      if (deadline.aborted) throw new BrowserFailure('browser_timeout');
      if (error instanceof BlockedUrlError) throw new BrowserFailure('blocked_url');
      if (error instanceof BrowserFailure) throw error;
      // Playwright errors can contain URLs, form data and page text.
      throw new BrowserFailure('browser_unavailable');
    } finally {
      cancel.removeEventListener('abort', interrupt);
      session.pending = undefined;
      if (!session.retiring) {
        const delay = Math.min(this.idleMs, session.expiresAt - Date.now());
        session.idle = setTimeout(() => void this.retire(scope, session), delay);
        session.idle.unref();
      }
    }
  }

  private async execute(session: Session, args: BrowserArgs, operator: boolean, signal: AbortSignal): Promise<BrowserView> {
    if (args.action === 'open') {
      const url = await assertPublicHttpUrl(args.url, this.options.urlGuard, signal);
      if (!session.page) {
        const browser = await session.pool.getBrowser();
        signal.throwIfAborted();
        session.context = await browser.newContext({ acceptDownloads: false, serviceWorkers: 'block' });
        signal.throwIfAborted();
        session.context.setDefaultTimeout(this.timeoutMs);
        await session.context.routeWebSocket('**/*', socket => socket.close());
        session.page = await session.context.newPage();
        session.context.on('page', popup => void popup.close().catch(() => {}));
      }
      const response = await session.page.goto(url.href, { waitUntil: 'domcontentloaded' });
      if (response?.headers()['x-browser-error'] === 'blocked_url') throw new BrowserFailure('blocked_url');
    }
    const page = session.page;
    if (!page || page.isClosed()) throw new BrowserFailure('browser_closed');
    if (args.action === 'takeover') session.takeover = true;
    if (args.action === 'resume') {
      if (await page.locator(protectedFields).count()) return { state: 'takeover' };
      session.approvedOrigin = new URL(page.url()).origin;
      session.takeover = false;
      await clearRefs(session);
      return { state: 'ready' };
    }
    if (args.action === 'scroll') {
      await page.mouse.wheel(0, args.direction === 'up' ? -500 : 500);
    }
    if ('ref' in args) {
      const handle = session.elements.get(args.ref);
      if (!handle || !await handle.isVisible().catch(() => false)) throw new BrowserFailure('browser_stale');
      if (!operator && (await page.locator(protectedFields).count()
          || await handle.evaluate(node => node.matches('input[type=email],input[type=tel]')))) {
        session.takeover = true;
        return { state: 'takeover' };
      }
      if (args.action === 'click') await handle.click();
      if (args.action === 'fill') {
        if (operator && new URL(page.url()).protocol !== 'https:') throw new BrowserFailure('blocked_url');
        await handle.fill(args.value);
      }
      if (args.action === 'select') await handle.selectOption(args.value);
    }
    return view(session, page, operator, args.action === 'screenshot');
  }

  private retire(scope: string, session: Session): Promise<void> {
    session.retiring ??= (async () => {
      clearTimeout(session.idle);
      const clean = await session.context?.close().then(() => true, () => false);
      if (clean && !session.takeover && !session.approvedOrigin && !this.stop.signal.aborted) {
        this.available.push(session.pool);
      } else {
        await session.pool.closeAll();
      }
      this.sessions.delete(scope);
    })();
    return session.retiring;
  }

  async close() {
    this.stop.abort();
    await Promise.allSettled([...this.sessions.values()].map(session => session.pending));
    await Promise.all([...this.sessions].map(([scope, session]) => this.retire(scope, session)));
    await Promise.all(this.available.splice(0).map(pool => pool.closeAll()));
  }
}
