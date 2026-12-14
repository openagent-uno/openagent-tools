#!/usr/bin/env node
import {readFileSync} from 'node:fs';
import {createWebService} from './service.js';
import {InteractiveBrowser} from './interactive.js';
import {webLimit} from './web-limits.js';

function start() {
  const credentials = process.env.OPENAGENT_WEB_CLIENTS_FILE;
  if (!credentials) throw new Error('Missing credentials');
  const port = webLimit('OPENAGENT_WEB_PORT', 4202);
  const service = createWebService({
    clients: JSON.parse(readFileSync(credentials, 'utf8')),
    maxActive: webLimit('OPENAGENT_WEB_CONCURRENCY', 12),
    browser: new InteractiveBrowser({
      maxSessions: webLimit('OPENAGENT_WEB_SESSIONS', 4),
      maxSessionsPerUser: webLimit('OPENAGENT_WEB_SESSIONS_PER_USER', 1),
      idleMs: webLimit('OPENAGENT_WEB_IDLE_MS', 120000),
    }),
  });
  service.server.listen(port, process.env.OPENAGENT_WEB_HOST || '127.0.0.1');
  const stop = () => { void service.close().catch(() => { process.exitCode = 1; }); };
  process.once('SIGINT', stop);
  process.once('SIGTERM', stop);
}

try {
  start();
} catch {
  // Parsing errors may contain credentials. Never echo the input or the exception.
  console.error('Cannot start the web service. Check its private client file and settings.');
  process.exitCode = 1;
}
