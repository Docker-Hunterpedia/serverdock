// The protection screens' logic (plan 0040, G): src/lib/guard.ts and src/lib/guardrules.ts.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { privateAddresses, ruleDifferences, ruleSummary } from '../src/lib/guardrules.ts';

test('the probe paths of the screen are those of the guard', () => {
	const paths = (file, from, to) => {
		const s = readFileSync(new URL(file, import.meta.url), 'utf8');
		const i = s.indexOf(from);
		return [...s.slice(i, s.indexOf(to, i)).matchAll(/["'](\/[^"']*)["']/g)].map((m) => m[1]);
	};
	const go = paths('../../internal/guard/probes.go', 'var probePack', '\n}');
	assert.ok(go.length > 20);
	assert.deepEqual(paths('../src/lib/guard.ts', 'export const PROBE_PATHS', '\n];'), go);
});

test('a rule reads in words, and hidden addresses are said to be hidden', () => {
	const r = { id: 1, name: 'x', action: 'limit', per_min: 10, match: { paths: ['/login'] } };
	assert.equal(ruleSummary(r), 'Limit to 10 a minute: paths /login');
	assert.equal(ruleSummary({ name: 'y', action: 'block', match: {} }, true), 'Block: addresses not shown');
});

test('what somebody else changed in the rules is named', () => {
	const a = { id: 1, name: 'a', action: 'block', match: { cidrs: ['203.0.113.0/24'] } };
	const b = { id: 2, name: 'b', action: 'block', match: { countries: ['DE'] } };
	const out = ruleDifferences([a, b], [{ ...a, state: 'off' }, { id: 3, name: 'c', action: 'check', match: { paths: ['/x'] } }]);
	assert.match(out.join('\n'), /Changed a: now .*off/);
	assert.match(out.join('\n'), /Added c/);
	assert.match(out.join('\n'), /Removed b\./);
	assert.match(ruleDifferences([a], [a])[0], /rules themselves are the same/);
});

test('loopback and private addresses are recognised', () => {
	assert.ok(privateAddresses(['127.0.0.1']));
	assert.ok(privateAddresses(['172.20.0.0/16']));
	assert.ok(!privateAddresses(['172.32.0.1', '203.0.113.9']));
});
