// Shared fixture for real-browser tests. Every browser is headless, uses a
// temporary profile and a port chosen by the browser, and is stopped here.
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { access, mkdir, mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js';
import { CDPConnection } from './cdp.js';

async function findBinary() {
  const candidates = [process.env.OPENAGENT_TEST_CHROME_BINARY,
    '/Applications/Chromium.app/Contents/MacOS/Chromium', '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/usr/bin/google-chrome', '/usr/bin/chromium', '/usr/bin/chromium-browser'];
  for (const candidate of candidates.filter(Boolean)) {
    try { await access(candidate); return candidate; } catch {}
  }
  return null;
}
export const binary = await findBinary();

const alive = (pid) => { try { process.kill(pid, 0); return true; } catch { return false; } };

// Undo in reverse: the client and the browser stop before their profile goes.
const cleanups = new WeakMap();
function cleanup(t, undo) {
  let stack = cleanups.get(t);
  if (!stack) {
    cleanups.set(t, stack = []);
    t.after(async () => { while (stack.length) await Promise.resolve().then(stack.pop()).catch(() => {}); });
  }
  stack.push(undo);
}

async function temporaryDirectory(t) {
  const directory = await mkdtemp(path.join(tmpdir(), 'openagent-browser-agent-'));
  cleanup(t, () => rm(directory, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }));
  return directory;
}

/** Pages by path. A value is HTML or a (request, response) function. */
export async function pages(t, routes) {
  const server = createServer((request, response) => {
    const route = routes[new URL(request.url, 'http://fixture').pathname];
    if (typeof route === 'function') return route(request, response);
    response.writeHead(route === undefined ? 404 : 200, { 'content-type': 'text/html; charset=utf-8' });
    response.end(route ?? '<h1>Not found</h1>');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  cleanup(t, async () => { server.closeAllConnections(); await new Promise((resolve) => server.close(resolve)); });
  const port = server.address().port;
  // "localhost" and "127.0.0.1" are different sites, so frames between them
  // live in different renderer processes.
  return { url: (pathname = '/') => `http://127.0.0.1:${port}${pathname}`, other: (pathname = '/') => `http://localhost:${port}${pathname}` };
}

async function connectMcp(t, environment) {
  const transport = new StdioClientTransport({ command: process.execPath, args: [fileURLToPath(new URL('./mcp-server.js', import.meta.url))],
    env: { PATH: process.env.PATH, HOME: process.env.HOME, TMPDIR: process.env.TMPDIR ?? '', ...environment }, stderr: 'pipe' });
  transport.stderr.on('data', () => {});
  const client = new Client({ name: 'fixture-host', version: '1' });
  await client.connect(transport);
  cleanup(t, () => client.close());
  const call = (name, args = {}, meta, options) => client.callTool({ name, arguments: args, ...(meta ? { _meta: meta } : {}) }, undefined, options);
  const textOf = (result) => result.content.filter((item) => item.type === 'text').map((item) => item.text).join('\n');
  const ok = async (name, args, meta) => {
    const result = await call(name, args, meta);
    if (result.isError) throw new Error(`${name} failed: ${textOf(result)}`);
    return textOf(result);
  };
  const tabs = async (meta) => JSON.parse((await ok('tabs_context_mcp', {}, meta)).split('\n')[0]).availableTabs;
  const open = async (url, meta) => {
    const tabId = Number((await ok('tabs_create_mcp', {}, meta)).match(/Tab ID: (\d+)/)[1]);
    if (url) await ok('navigate', { tabId, url }, meta);
    return tabId;
  };
  const evaluate = async (tabId, expression) => {
    const value = await ok('javascript_tool', { tabId, action: 'javascript_exec', text: expression });
    return value === 'undefined' ? undefined : JSON.parse(value);
  };
  return { client, call, ok, textOf, tabs, open, evaluate };
}

/** Supervised browser over WebSocket plus one MCP server attached to it. */
export async function browser(t, { flags = [], environment = {} } = {}) {
  const profile = await temporaryDirectory(t);
  const child = spawn(binary, ['--headless=new', '--no-first-run', '--no-default-browser-check', '--use-mock-keychain',
    ...(process.platform === 'linux' ? ['--no-sandbox', '--disable-dev-shm-usage'] : []), '--disable-background-networking',
    '--remote-debugging-port=0', `--user-data-dir=${profile}`, ...flags, 'about:blank'], { stdio: 'ignore' });
  let cdp;
  cleanup(t, async () => {
    try { await Promise.race([cdp?.send('Browser.close'), delay(500)]); } catch {}
    cdp?.close();
    for (let i = 0; i < 40 && alive(child.pid) && child.exitCode === null; i++) await delay(50);
    child.kill('SIGKILL');
  });
  let marker;
  for (let i = 0; i < 200 && !marker; i++) {
    await delay(50);
    marker = await readFile(path.join(profile, 'DevToolsActivePort'), 'utf8').then((value) => value.trim().split('\n'), () => undefined);
    if (marker?.length !== 2) marker = undefined;
  }
  if (!marker) throw new Error('The fixture browser did not start');
  cdp = new CDPConnection(`ws://127.0.0.1:${marker[0]}${marker[1]}`);
  await cdp.connect();
  const mcp = await connectMcp(t, { OPENAGENT_CHROME_PROFILE_DIR: profile, OPENAGENT_CHROME_CDP_PORT: marker[0], OPENAGENT_BROWSER_EXTERNAL: '1', ...environment });
  return { ...mcp, cdp, profile };
}

/** The sidecar starts and owns the browser over inherited pipes: no port at all. */
export async function pipeBrowser(t, environment = {}) {
  const directory = await temporaryDirectory(t);
  await mkdir(path.join(directory, 'profile'));
  return { directory, ...await connectMcp(t, { OPENAGENT_CHROME_TRANSPORT: 'pipe', OPENAGENT_CHROME_HEADLESS: 'true', OPENAGENT_CHROME_BINARY: binary,
    OPENAGENT_CHROME_PROFILE_DIR: path.join(directory, 'profile'), OPENAGENT_CHROME_EXTENSIONS_DIR: path.join(directory, 'extensions'), ...environment }) };
}
