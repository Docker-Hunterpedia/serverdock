// The lines between the services of a project (src/lib/projectgraph.ts).
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { columnsOf, curve } from '../src/lib/projectgraph.ts';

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

test('a line ends at the left edge of what is used, or beside both in one column', () => {
	const box = (left, top) => ({ left, right: left + 100, top, bottom: top + 40 });
	assert.deepEqual(curve(box(0, 0), box(200, 100)), { d: 'M100 20C148 20 147 120 195 120', x: 195, y: 120 });
	assert.equal(curve(box(0, 0), box(0, 100)).x, 105);
});
