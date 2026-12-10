// The Overview's fixed words (src/lib/labels.ts, plan 0016 D16): a key from the server that is also a name on
// Object.prototype finds nothing and never throws.
import assert from 'node:assert/strict';
import test from 'node:test';
import { byLabel, checkState, deployWord, kindLabel, reasonLabel, statusWord } from '../src/lib/labels.ts';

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
