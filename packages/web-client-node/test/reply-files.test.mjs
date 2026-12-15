import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createWebReplyFiles } from '../index.js';

const pdf = label => ({
  mimeType: 'application/pdf', filename: 'guide.pdf', data: Buffer.from('%PDF-1.5\n' + label + '\n%%EOF').toString('base64'),
});

test('private per-turn references expose no bytes and cannot cross turns', () => {
  const turn = createWebReplyFiles();
  const input = pdf('version one');
  const ref = turn.admit(input);
  assert.equal(turn.admit(input), ref);
  assert.equal(ref.name, 'guide.pdf');
  assert.equal(createWebReplyFiles().resolve(ref.id), undefined);
  assert.equal(turn.resolve('https://example.org'), undefined);
  assert.ok(!JSON.stringify([ref, turn]).includes(input.data));
  turn.resolve(ref.id).bytes.fill(0);
  assert.equal(turn.resolve(ref.id).bytes.toString('base64'), input.data);
});

test('rejects malformed, mislabeled or excessive files and sanitizes names', () => {
  const turn = createWebReplyFiles();
  assert.equal(turn.admit({ ...pdf('bad'), mimeType: 'image/png' }), undefined);
  assert.equal(turn.admit({ ...pdf('bad'), data: pdf('bad').data + '!' }), undefined);
  assert.equal(turn.admit({ ...pdf('bad'), mimeType: 'text/html' }), undefined);
  const name = turn.admit({ ...pdf('first'), filename: '../secret.html' }).name;
  assert.equal(name, 'document.pdf');
  for (let i = 1; i <= 3; i++) assert.ok(turn.admit(pdf(i)));
  assert.equal(turn.admit(pdf(4)), undefined);
});
