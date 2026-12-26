// The page and the server must agree on which names hold a secret: one table, read by both (internal/compose has its test).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { looksSecret } from '../src/lib/dotenv.ts';

const table = JSON.parse(readFileSync(new URL('../../internal/compose/testdata/secretnames.json', import.meta.url), 'utf8'));

test('a secret by its name', () => {
	for (const n of table.secret_names) assert.ok(looksSecret(n, 'long-enough-value'), n);
	for (const n of table.plain_names) assert.ok(!looksSecret(n, 'long-enough-value'), n);
});

test('a secret by its value', () => {
	for (const v of table.secret_values) assert.ok(looksSecret('SOME_SETTING', v), v);
	for (const v of table.plain_values) assert.ok(!looksSecret('SOME_SETTING', v), v);
});

test('a long word costs little', () => {
	const t = performance.now();
	for (const v of ['a'.repeat(64_000), 'a.'.repeat(32_000), 'x://'.repeat(16_000)]) looksSecret('SOME_SETTING', v);
	assert.ok(performance.now() - t < 1000, `${Math.round(performance.now() - t)} ms`);
});
