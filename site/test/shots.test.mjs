import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const script = fileURLToPath(new URL('../scripts/shots.mjs', import.meta.url));

test('shots.mjs refuses a missing argument and any host that is not local', () => {
	for (const args of [[], ['http://127.0.0.1:4322'], ['https://example.com', '/tmp/x'], ['http://127.0.0.1.evil.example:80', '/tmp/x']]) {
		const r = spawnSync('node', [script, ...args], { encoding: 'utf8' });
		assert.equal(r.status, 2, args.join(' '));
		assert.match(r.stderr, /usage: shots\.mjs/);
	}
});
