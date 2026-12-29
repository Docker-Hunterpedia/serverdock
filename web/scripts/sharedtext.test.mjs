import assert from 'node:assert/strict';
import { test } from 'node:test';
import { envChanges, envLines } from '../src/lib/sharedtext.ts';

const vars = ['plain', 'two words', 'a "b" \\ c', 'line\nbreak', 'x # y', ' padded ', '$HOME', ''].map((value, i) => ({ name: `V${i}`, value }));

test('what is written is read back, so saving it unchanged changes nothing', () => {
	assert.deepEqual(envChanges(vars, envLines(vars)), { set: [], remove: [] });
});
test('a changed, a new and a removed name', () => {
	assert.deepEqual(envChanges([{ name: 'A', value: '1' }, { name: 'B', value: '2' }], 'A=3\nC=4'), { set: [{ name: 'A', value: '3' }, { name: 'C', value: '4' }], remove: ['B'] });
});
test('a line that is no variable saves nothing, and its text is not repeated', () => {
	const out = envChanges([], 'secret-value');
	assert.ok('problem' in out && out.problem.startsWith('Line 1:') && !out.problem.includes('secret-value'));
});
