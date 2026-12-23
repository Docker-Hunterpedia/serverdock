// The Overview's fixed words (src/lib/labels.ts, plan 0016 D16): a key from the server that is also a name on
// Object.prototype finds nothing and never throws.
import assert from 'node:assert/strict';
import test from 'node:test';
import { unlessLost, byLabel, checkState, deployWord, kindLabel, reasonLabel, statusWord } from '../src/lib/labels.ts';

const HOSTILE = ['constructor', '__proto__', 'toString', 'hasOwnProperty', 'valueOf'];

test('a prototype name gives undefined, and never throws', () => {
	for (const k of HOSTILE) {
		for (const f of [kindLabel, reasonLabel, byLabel, statusWord, deployWord]) assert.equal(f(k), undefined, `${f.name || 'lookup'}(${k})`);
	}
	assert.equal(kindLabel(undefined), undefined);
});

test('a check state that is not known reads as unknown, whatever its name', () => {
	for (const k of HOSTILE) assert.equal(checkState(k).word, 'Unknown');
	assert.equal(checkState('ok').word, 'OK');
});

test('known keys still map', () => {
	assert.equal(kindLabel('signed_in'), 'signed in');
	assert.equal(reasonLabel('health_timeout'), 'the health check timed out');
	assert.equal(byLabel('you'), 'by you');
});

test('Recent activity: a run of the same event is one line with its count and oldest time; deploys never merge; at most 10 lines', async () => {
	const { collapseRuns } = await import('../src/lib/labels.ts');
	const signIn = (at) => ({ kind: 'signed_in', at, by: 'you', result: 'ok' });
	const items = [
		signIn('2026-12-11T12:15:00Z'),
		signIn('2026-12-11T11:00:00Z'),
		signIn('2026-12-11T10:08:00Z'),
		{ kind: 'deploy', at: '2026-12-11T10:00:00Z', by: 'you', subject: 'a/b', number: 2 },
		{ kind: 'deploy', at: '2026-12-11T09:59:00Z', by: 'you', subject: 'a/b', number: 1 },
		signIn('2026-12-11T09:00:00Z'),
		{ kind: 'signed_in', at: '2026-12-11T08:00:00Z', by: 'you', result: 'failed' }
	];
	const out = collapseRuns(items);
	assert.deepEqual(out.map((l) => [l.kind, l.n]), [['signed_in', 3], ['deploy', 1], ['deploy', 1], ['signed_in', 1], ['signed_in', 1]]);
	assert.equal(out[0].at, '2026-12-11T12:15:00Z');
	assert.equal(out[0].from, '2026-12-11T10:08:00Z');
	const many = Array.from({ length: 20 }, (_, i) => ({ kind: i % 2 ? 'signed_in' : 'signed_out', at: `2026-12-11T10:${String(59 - i).padStart(2, '0')}:00Z` }));
	assert.equal(collapseRuns(many).length, 10);
	assert.equal(collapseRuns(many, 3).length, 3);
});

test('another person and a token are named; you and the system are fixed words', () => {
	assert.equal(byLabel('user', 'carol'), 'by carol');
	assert.equal(byLabel('api_token', 'alice, token ci'), 'by alice, token ci');
	assert.equal(byLabel('you', 'alice'), 'by you');
	for (const k of ['environment_added', 'environment_set', 'environment_deleted', 'person_invited', 'person_joined', 'role_changed', 'person_removed']) assert.ok(kindLabel(k), k);
});

test('a name somebody else chose cannot reorder the text around it', () => {
	assert.equal(byLabel('api_token', 'alice, token \u202egnp.exe\u2066'), 'by alice, token gnp.exe');
	assert.equal(byLabel('user', '\u200f\u061cbob'), 'by bob');
});

test('a lost answer drops the words that say nothing happened', () => {
	assert.equal(unlessLost('network', 'Not saved: ', 'Could not reach the server.'), 'Could not reach the server.');
	assert.equal(unlessLost('conflict', 'Not saved: ', 'changed meanwhile'), 'Not saved: changed meanwhile');
});
