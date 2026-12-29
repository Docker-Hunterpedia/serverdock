// The columns of the services of a project (src/lib/projectgraph.ts).
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { columnsOf } from '../src/lib/projectgraph.ts';

const link = (from, to) => ({ from, to, names: ['X'] });

test('a service stands left of what it uses, and one with no link stands alone', () => {
	const got = columnsOf(['web', 'api', 'worker', 'db', 'docs'], [link('web', 'api'), link('api', 'db'), link('worker', 'api'), link('worker', 'db')]);
	assert.deepEqual(got, { columns: [['web', 'worker'], ['api'], ['db']], alone: ['docs'] });
});

test('services that use each other end in columns too, and every one is shown once', () => {
	const { columns, alone } = columnsOf(['a', 'b', 'c'], [link('a', 'b'), link('b', 'a'), link('b', 'c')]);
	assert.deepEqual(columns.flat().sort(), ['a', 'b', 'c']);
	assert.deepEqual(alone, []);
});

test('a link to itself or to a service that is not on the board is left out', () => {
	assert.deepEqual(columnsOf(['a', 'b'], [link('a', 'a'), link('a', 'gone')]), { columns: [], alone: ['a', 'b'] });
});
