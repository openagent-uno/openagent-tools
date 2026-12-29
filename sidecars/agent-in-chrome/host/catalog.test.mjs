import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js';

const recordedPath = new URL('../../../packages/device-tools/src/openagent_device_tools/sidecar-manifests.json', import.meta.url);

test('the recorded catalog is exactly what this server lists', async (t) => {
  const recorded = await readFile(recordedPath, 'utf8').then((value) => JSON.parse(value)['agent-in-chrome'], () => null);
  if (!recorded) return t.skip('Not in the source repository');
  const client = new Client({ name: 'catalog', version: '1' });
  await client.connect(new StdioClientTransport({ command: process.execPath, args: [fileURLToPath(new URL('./mcp-server.js', import.meta.url))],
    env: { PATH: process.env.PATH, HOME: process.env.HOME }, stderr: 'ignore' }));
  t.after(() => client.close());
  const { tools } = await client.listTools();
  assert.deepEqual(tools.map(({ name, description, inputSchema }) => ({ name, description, input_schema: inputSchema })),
    recorded.tools.map(({ name, description, input_schema }) => ({ name, description, input_schema })));
  assert.equal(client.getServerVersion().version, recorded.version);
  // A model reads this at every turn.
  assert.ok(JSON.stringify(tools.map((tool) => [tool.name, tool.description, tool.inputSchema])).length < 19000);
});
