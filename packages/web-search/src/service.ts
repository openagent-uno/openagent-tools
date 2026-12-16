import {createHash} from 'node:crypto';
import {createServer, type IncomingMessage, type ServerResponse} from 'node:http';
import {isAxiosError} from 'axios';
import {z} from 'zod';
import {InteractiveBrowser, browserArgsSchema} from './interactive.js';
import {SearchUnavailableError} from './search-engine.js';
import {isUpstreamFailure, upstreamFailure} from './upstream-failure.js';
import {WebTools} from './web.js';
import {pdfText} from './pdf.js';
import {officeText} from './office.js';

const identity = z.string().regex(/^[a-zA-Z0-9_.:-]{1,192}$/);
const envelope = z.object({
  tenant: identity, principal: identity, session: identity, args: z.record(z.string(), z.unknown()),
}).strict();
const search = z.object({
  query: z.string().trim().min(1).max(512),
  kind: z.enum(['web', 'images']).default('web'),
  limit: z.number().int().min(1).max(50).default(5),
  country: z.string().regex(/^[a-zA-Z]{2}$/).optional(),
  language: z.string().regex(/^[a-zA-Z]{2,3}(-[a-zA-Z]{2})?$/).optional(),
}).strict().refine(v => v.kind === 'images' || v.limit <= 10);
const read = z.object({
  url: z.string().url().max(4096),
  maxChars: z.number().int().min(1).max(48000).optional(),
  render: z.boolean().optional(),
}).strict();
const clientSchema = z.object({
  app: identity,
  token: z.string().regex(/^[\x21-\x7e]{32,256}$/),
  access: z.enum(['read', 'browse', 'operator', 'monitor']),
  perMinute: z.number().int().min(1).max(100000).default(300),
  perUser: z.number().int().min(1).max(1000).default(20),
}).strict();
type Client = z.infer<typeof clientSchema>;
const digest = (...fields: unknown[]) => createHash('sha256').update(JSON.stringify(fields)).digest('hex');
const routes = ['/v1/search', '/v1/read', '/v1/browser', '/v1/operator'] as const;

class Rejected extends Error {
  constructor(readonly status: number, readonly code: string) { super(code); }
}

async function parseBody(request: IncomingMessage) {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of request.iterator({destroyOnReturn: false})) {
    size += chunk.length;
    if (size > 16384) {
      request.resume();
      throw new Rejected(413, 'request_too_large');
    }
    chunks.push(chunk);
  }
  try {
    return envelope.parse(JSON.parse(Buffer.concat(chunks).toString('utf8')));
  } catch {
    throw new Rejected(400, 'invalid_request');
  }
}

function send(response: ServerResponse, status: number, body: unknown) {
  if (response.destroyed || response.writableEnded) return;
  const data = JSON.stringify(body);
  if (Buffer.byteLength(data) > 15 * 1024 * 1024) throw new Rejected(413, 'response_too_large');
  response.writeHead(status, {'Content-Type': 'application/json', 'Cache-Control': 'no-store'});
  response.end(data);
}

class Budgets {
  private readonly buckets = new Map<string, {count:number, until:number}>();
  private active = 0;

  constructor(private readonly maxActive: number) {}

  admit(client: Client, user: string) {
    if (this.active >= this.maxActive) throw new Rejected(503, 'web_busy');
    const now = Date.now();
    if (this.buckets.size >= 10000) {
      for (const [id,bucket] of this.buckets) if (bucket.until <= now) this.buckets.delete(id);
      if (this.buckets.size >= 10000) throw new Rejected(503, 'web_busy');
    }
    const app = digest(client.app, client.access);
    const checks = [[app, client.perMinute], [digest(app,user), client.perUser]] as const;
    for (const [id,limit] of checks) {
      const bucket = this.buckets.get(id);
      if (bucket && bucket.until > now && bucket.count >= limit) throw new Rejected(429, 'web_quota');
    }
    for (const [id] of checks) {
      const bucket = this.buckets.get(id);
      if (!bucket || bucket.until <= now) this.buckets.set(id,{count:1, until:now + 60000});
      else bucket.count++;
    }
    this.active++;
    return () => { this.active--; };
  }
}

interface ServiceOptions {
  clients: unknown;
  tools?: Pick<WebTools,'search'|'read'|'close'>;
  browser?: Pick<InteractiveBrowser,'call'|'close'>;
  maxActive?: number;
  timeoutMs?: number;
}

export function createWebService(options: ServiceOptions) {
  const clients = new Map<string, Client>();
  for (const client of z.array(clientSchema).min(1).max(256).parse(options.clients)) {
    const key = digest('Bearer ' + client.token);
    if (clients.has(key)) throw new Error('Duplicate web service credential');
    clients.set(key, client);
  }
  const tools = options.tools ?? new WebTools();
  const browser = options.browser ?? new InteractiveBrowser();
  const budget = new Budgets(options.maxActive ?? 12);
  const counters = new Map<string, number>();
  const cache = new Map<string,{result:unknown,expires:number}>();
  function increment(key:string, amount=1) {
    counters.set(key, (counters.get(key) ?? 0) + amount);
  }
  const server = createServer({requestTimeout: 10000, headersTimeout: 5000, connectionsCheckingInterval: 1000}, async (req,res) => {
    const route = routes.find(item => item === req.url);
    const client = clients.get(digest(req.headers.authorization));
    if (req.method === 'GET' && req.url === '/healthz') return send(res,200,{ok:true});
    if (!client) return send(res,401,{error:'unauthorized'});
    if (client.access === 'monitor' && req.method === 'GET' && req.url === '/v1/metrics') {
      return send(res,200,{counters:Object.fromEntries(counters)});
    }
    if (req.method !== 'POST' || !route) return send(res,404,{error:'unknown_operation'});
    const operator = route === '/v1/operator';
    if (client.access === 'monitor' || operator !== (client.access === 'operator')
        || (route === '/v1/browser' && client.access !== 'browse')) {
      return send(res,403,{error:'forbidden'});
    }
    if (req.headers['content-type']?.split(';')[0].trim() !== 'application/json') {
      return send(res,415,{error:'expected_json'});
    }

    const started = Date.now();
    const abort = new AbortController();
    // Complete the client response even if input or a provider stalls. Keep the
    // admission slot until the actual work settles, including browser cleanup.
    const timer = setTimeout(() => {
      abort.abort();
      if (!req.complete && !res.headersSent) res.setHeader('Connection', 'close');
      send(res,504,{error:'web_timeout'});
    }, options.timeoutMs ?? 18000);
    const key = client.app + route;
    res.on('close', () => { if (!res.writableFinished) abort.abort(); });
    let release: (() => void) | undefined;
    try {
      const {tenant,principal,session,args} = await parseBody(req);
      abort.signal.throwIfAborted();
      const user = digest(client.app,tenant,principal);
      release = budget.admit(client,user);
      let result: unknown;
      if (route === '/v1/search') {
        const query = search.parse(args);
        // Only cache public snippets, partitioned even between two users of the same app.
        const cacheKey = digest(user,query);
        const hit = cache.get(cacheKey);
        if (hit && hit.expires > started) {
          increment(key+'/cache');
          result = hit.result;
        } else {
          increment(key+'/requests');
          const response = await tools.search(query,abort.signal);
          abort.signal.throwIfAborted();
          if (!response.results.length) increment(key+'/results/empty');
          if (response.results.length && Buffer.byteLength(JSON.stringify(response)) <= 65536) {
            if (cache.size >= 128) cache.delete(cache.keys().next().value!);
            cache.set(cacheKey,{result:response,expires:Date.now()+30000});
          }
          result = response;
        }
      } else if (route === '/v1/read') {
        const options = read.parse(args);
        const page = await tools.read(options,abort.signal);
        if (page.attachment?.mimeType === 'application/pdf' && !page.text) {
          Object.assign(page, await pdfText(page.attachment.data, options.maxChars ?? 12000, abort.signal));
        } else if (page.attachment && !page.text) {
          Object.assign(page, await officeText(page.attachment, options.maxChars ?? 12000, abort.signal));
        }
        result = page;
      } else {
        const command = browserArgsSchema.parse(args);
        if (operator ? command.action === 'open' : ['resume', 'screenshot'].includes(command.action)) {
          throw new Rejected(403,'forbidden');
        }
        result = await browser.call(digest(user,session),command,abort.signal,operator,user);
      }
      abort.signal.throwIfAborted();
      send(res,200,{result,untrusted:true});
    } catch (error) {
      const code = error instanceof Error && 'code' in error ? String(error.code) : '';
      if (error instanceof Rejected) send(res,error.status,{error:error.code});
      else if (abort.signal.aborted || code === 'browser_timeout' || (error instanceof Error && error.name === 'TimeoutError')) send(res,504,{error:'web_timeout'});
      else if (code === 'response_too_large') send(res,413,{error:code});
      else if (error instanceof z.ZodError) send(res,400,{error:'invalid_arguments'});
      else if (code === 'blocked_url') send(res,403,{error:code});
      else if (/^browser_[a-z_]+$/.test(code)) send(res,409,{error:code});
      else if (route === '/v1/read' && isAxiosError(error) && [401,403,451].includes(error.response?.status ?? 0)) {
        increment(key+'/source_refused');
        increment(key+'/failure/http_refused');
        send(res,502,{error:'source_refused'});
      } else {
        const failures = error instanceof SearchUnavailableError
          ? error.failures.filter(isUpstreamFailure) : [];
        for (const failure of new Set(failures.length ? failures : [upstreamFailure(error)])) {
          increment(key+'/failure/'+failure);
        }
        send(res,502,{error:'web_unavailable'});
      }
    } finally {
      clearTimeout(timer);
      release?.();
      increment(key+'/status/'+(res.destroyed && !res.writableFinished ? 499 : res.statusCode));
      increment(key+'/elapsed_ms',Date.now()-started);
    }
  });
  return {
    server,
    async close() {
      const stopped = new Promise<void>(resolve => server.close(() => resolve()));
      server.closeAllConnections();
      await stopped;
      await Promise.all([tools.close(),browser.close()]);
      cache.clear();
    },
  };
}
