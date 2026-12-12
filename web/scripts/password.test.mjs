import { test } from 'node:test';
import assert from 'node:assert/strict';
import { passwordStrength } from '../src/lib/password.ts';

test('segments follow length only', () => {
	assert.equal(passwordStrength('', 'admin').segments, 0);
	assert.equal(passwordStrength('a'.repeat(9), 'admin').segments, 1);
	assert.equal(passwordStrength('a'.repeat(12), 'admin').segments, 2);
	assert.equal(passwordStrength('a'.repeat(16), 'admin').segments, 3);
	assert.equal(passwordStrength('a'.repeat(20), 'admin').segments, 4);
});
test('words and rules', () => {
	const s = passwordStrength('sample-pw', 'admin');
	assert.equal(s.word, 'Too short');
	assert.deepEqual(s.rules.map((r) => r.met), [false, true]);
	assert.equal(passwordStrength('a'.repeat(25), 'admin').word, 'Longer');
});
test('the username as the password is not different', () => {
	const s = passwordStrength('ADMINADMINADMIN', 'adminadminadmin');
	assert.equal(s.rules[1].met, false);
});
test('counts characters, not bytes', () => {
	assert.equal(passwordStrength('é'.repeat(12), 'x').rules[0].met, true);
});
