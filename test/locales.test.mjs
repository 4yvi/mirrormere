import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

const root = new URL('..', import.meta.url);
const read = (path) => readFileSync(new URL(path, root), 'utf8');
const readAll = (dir, suits) =>
  readdirSync(new URL(dir, root))
    .filter(suits)
    .map((name) => read(dir + name))
    .join('\n');
const en = JSON.parse(read('ext/_locales/en/messages.json'));
const ru = JSON.parse(read('ext/_locales/ru/messages.json'));

test('both locales have the same keys and placeholders', () => {
  assert.deepEqual(Object.keys(ru).sort(), Object.keys(en).sort());
  const placeholders = ({ message }) => [...new Set(message.match(/\$\d/g))].sort();
  for (const key of Object.keys(en)) assert.deepEqual(placeholders(ru[key]), placeholders(en[key]), key);
});

test('every text and every reason code of the helper is in the locales', () => {
  const ext = readAll('ext/', (name) => /\.(js|html|json)$/.test(name));
  const helper = readAll('helper/', (name) => name.endsWith('.go') && !name.endsWith('_test.go'));
  const find = (text, ...patterns) => patterns.flatMap((p) => [...text.matchAll(p)].map((m) => m[1]));
  const used = [
    ...find(ext, /\bt\('(\w+)'/g, /code: '(\w+)'/g, /refuse\('(\w+)'/g, /data-text="(\w+)"/g, /__MSG_(\w+)__/g),
    ...find(helper, /because\("(\w+)"/g, /dueTo\(\w+, "(\w+)"/g, /Code: "(\w+)"/g),
  ];
  assert.ok(used.length > 80);
  for (const key of used) assert.ok(en[key], key);
});
