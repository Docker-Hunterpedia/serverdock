import assert from 'node:assert/strict';
import { test } from 'node:test';
import { CARD_H, CARD_W, place } from '../src/lib/canvaslayout.ts';

const link = (from, to) => ({ from, to, names: ['X'] });
const apart = (pos) => {
	const all = [...pos.values()];
	return all.every((a, i) => all.slice(i + 1).every((b) => Math.abs(a.x - b.x) >= CARD_W || Math.abs(a.y - b.y) >= CARD_H));
};

test('a saved place is kept and a new card does not cover it', () => {
	const pos = place(['api', 'db'], [], new Map([['db', { x: 0, y: 0 }]]));
	assert.deepEqual(pos.get('db'), { x: 0, y: 0 });
	assert.ok(apart(pos));
});
test('what uses stands left of what is used', () => {
	const pos = place(['db', 'api'], [link('api', 'db')], new Map());
	assert.ok(pos.get('api').x < pos.get('db').x);
});
test('200 services have 200 places, none covered', () => {
	const names = Array.from({ length: 200 }, (_, i) => `s${i}`);
	const pos = place(names, [], new Map());
	assert.equal(pos.size, 200);
	assert.ok(apart(pos));
});

test('saving one card leaves all others where they are', () => {
	const names = ['api', 'web', 'db', 'cache', 'a', 'b', 'c'];
	const links = [link('web', 'api'), link('api', 'db'), link('api', 'cache')];
	const was = place(names, links, new Map());
	for (const moved of names) {
		const now = place(names, links, new Map([[moved, { x: -3000, y: -3000 }]]));
		for (const n of names.filter((n) => n !== moved)) assert.deepEqual(now.get(n), was.get(n), `${moved} moved ${n}`);
	}
});
test('a covered card goes elsewhere, and not while the other is still held', () => {
	const was = place(['a', 'b'], [], new Map());
	const on = new Map([['a', was.get('b')]]);
	assert.ok(apart(place(['a', 'b'], [], on)));
	assert.deepEqual(place(['a', 'b'], [], on, 'a').get('b'), was.get('b'));
});

test('larger cards, as with larger text, get places that do not cover each other', () => {
	const cell = { w: CARD_W * 2, h: CARD_H * 2 };
	const at = [...place(['a', 'b', 'c', 'd', 'e', 'f'], [{ from: 'a', to: 'b' }], new Map(), '', cell).values()];
	for (const [i, a] of at.entries()) for (const b of at.slice(i + 1)) assert.ok(Math.abs(a.x - b.x) >= cell.w || Math.abs(a.y - b.y) >= cell.h, JSON.stringify([a, b]));
});

const chain = ['web', 'api', 'db', 'worker'];
const chained = [link('web', 'api'), link('api', 'db'), link('db', 'worker')];
const xs = (pos) => new Set([...pos.values()].map((p) => p.x)).size;

test('four columns in a narrow board are wrapped into rows, and stay in one row in a wide one', () => {
	assert.equal(xs(place(chain, chained, new Map(), '', undefined, { w: 820, h: 410 })), 2);
	assert.equal(xs(place(chain, chained, new Map(), '', undefined, { w: 1170, h: 360 })), 4);
	assert.equal(xs(place(chain, chained, new Map())), 4);
	const narrow = place(chain, chained, new Map(), '', undefined, { w: 340, h: 600 });
	assert.equal(xs(narrow), 1);
	assert.ok(apart(narrow));
});

test('wrapping moves no saved card, and saving one moves no other', () => {
	const room = { w: 820, h: 410 };
	const was = place(chain, chained, new Map(), '', undefined, room);
	for (const moved of chain) {
		const saved = new Map([[moved, { x: -3000, y: -3000 }]]);
		const now = place(chain, chained, saved, '', undefined, room);
		assert.deepEqual(now.get(moved), { x: -3000, y: -3000 });
		for (const n of chain.filter((n) => n !== moved)) assert.deepEqual(now.get(n), was.get(n), `${moved} moved ${n}`);
	}
	assert.ok(apart(place(chain, chained, new Map([['worker', was.get('web')]]), '', undefined, room)));
});

test('a board that wrapping would not make more readable is left as it is', () => {
	// Five cards without links stand in one column already: no other number of columns helps.
	const names = ['a', 'b', 'c', 'd', 'e'];
	assert.deepEqual(place(names, [], new Map(), '', undefined, { w: 820, h: 410 }), place(names, [], new Map()));
});
