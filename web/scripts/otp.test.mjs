// The one-time code normaliser (plan 0025 D8, step B2).
import assert from 'node:assert/strict';
import test from 'node:test';
import { normaliseCode } from '../src/lib/otp.ts';

test('spaces are dropped: "482 913" is "482913"', () => assert.equal(normaliseCode('482 913'), '482913'));
test('letters and punctuation are dropped', () => {
	assert.equal(normaliseCode('4a8-2b9_1c3'), '482913');
	assert.equal(normaliseCode('abc'), '');
	assert.equal(normaliseCode('４８２'), '', 'full-width digits are not digits');
});
test('at most 6 digits', () => {
	assert.equal(normaliseCode('48291357'), '482913');
	assert.equal(normaliseCode('482 913 57'), '482913');
});
test('an empty string stays empty, and a partial code is kept as typed', () => {
	assert.equal(normaliseCode(''), '');
	assert.equal(normaliseCode('48'), '48');
});
