import { test } from 'node:test';
import assert from 'node:assert/strict';
import { cleanText, isKeyPress } from '../src/lib/terminalproto.ts';

test('text loses its control characters, not its tabs and line breaks', () => {
	assert.equal(cleanText('a\t b\r\n\x1b[201~\x0f\x03\x00\x7f\x9bc'), 'a\t b\r\n[201~c');
});

test('what a key sends goes as it is, and text does not count as a key', () => {
	for (const key of ['a', '\r', '\x03', '\x1b', '\x1bb', '\x1b\r', '\x1b[A', '\x1bOP', '\x1b[3~', '\x1b[1;5C', '\x1b[<0;3;4M', '\x1b[M !!', '\x1b[C\x1b[C\x1bOD'])
		assert.ok(isKeyPress(key), JSON.stringify(key));
	for (const text of ['ab', 'ls\r', 'x\x0f', '\x1b[201~\x0f', '\x1b[200~a\x1b[201~']) assert.ok(!isKeyPress(text), JSON.stringify(text));
});
