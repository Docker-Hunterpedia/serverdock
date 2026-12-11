// The "▲" must not come back (plan 0025 D3): the warning triangle is a status icon now (StatusIcon.svelte). It may appear
// only in the server-heading mapping (src/lib/heading.ts). The escaped forms count too.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const src = fileURLToPath(new URL('../src', import.meta.url));
const ALLOWED = new Set(['lib/heading.ts']);
const TRIANGLE = /▲|\\u25b2|\\u\{25b2\}|&#9650;|&#x25b2;|&blacktriangle;/i;

const walk = (dir) => readdirSync(dir).flatMap((n) => (statSync(join(dir, n)).isDirectory() ? walk(join(dir, n)) : [join(dir, n)]));

export function triangleSites(files) {
	return files.flatMap(([name, text]) => (ALLOWED.has(name) ? [] : text.split('\n').flatMap((l, i) => (TRIANGLE.test(l) ? [`${name}:${i + 1}`] : []))));
}

test('no triangle anywhere under web/src except the server-heading mapping', () => {
	const files = walk(src)
		.filter((f) => /\.(svelte|ts|css|html)$/.test(f) && !f.endsWith('api-types.ts'))
		.map((f) => [relative(src, f), readFileSync(f, 'utf8')]);
	assert.deepEqual(triangleSites(files), []);
});

test('the gate finds a triangle in a fixture, in any spelling', () => {
	assert.deepEqual(triangleSites([['a.svelte', 'x\n<span>▲</span>'], ['b.ts', "'\\u25b2'"], ['lib/heading.ts', '▲']]), ['a.svelte:2', 'b.ts:1']);
});
