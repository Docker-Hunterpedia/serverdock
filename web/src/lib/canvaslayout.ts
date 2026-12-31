// Where the cards of a canvas stand (plan 0051 D1). Pure, so node can test it.
import { columnsOf, type Link } from './projectgraph.ts';

export type Point = { x: number; y: number };
export type CardPosition = Point & { service: string };
export const CARD_W = 272;
export const CARD_H = 208;
/** A column of services without links is cut here, so that many of them make a board and not a tower. */
const TALL = 5;

/** A saved place is kept. A service without one has the place it would have if nothing were saved, in the order of
 *  columnsOf (what uses something stands to its left), so saving one card moves no other. It looks for a free place only
 *  when a saved card covers its own; the card being held covers none. */
export function place(names: string[], links: Link[], saved: Map<string, Point>, held = '', cell = { w: CARD_W, h: CARD_H }): Map<string, Point> {
	const [COL, ROW] = [cell.w + 112, cell.h + 48];
	const overlaps = (a: Point, b: Point) => Math.abs(a.x - b.x) < cell.w + 16 && Math.abs(a.y - b.y) < cell.h + 16;
	const { columns, alone } = columnsOf(names, links);
	const free = (taken: Point[], col: number, tall: number) => {
		for (let c = col, row = 0; ; row++) {
			if (row >= tall) [c, row] = [c + 1, 0];
			const p = { x: c * COL, y: row * ROW };
			if (!taken.some((t) => overlaps(p, t))) return p;
		}
	};
	const slots = new Map<string, { at: Point; col: number; tall: number }>();
	const slot = (n: string, col: number, tall: number) => {
		const at = free([...slots.values()].map((s) => s.at), col, tall);
		slots.set(n, { at, col, tall });
	};
	columns.forEach((list, col) => list.forEach((n) => slot(n, col, Infinity)));
	for (const n of alone) slot(n, columns.length, Math.max(TALL, Math.ceil(Math.sqrt(alone.length))));

	const out = new Map<string, Point>();
	const covers: Point[] = [];
	for (const n of names) {
		const p = saved.get(n);
		if (!p) continue;
		out.set(n, p);
		if (n !== held) covers.push(p);
	}
	const loose = [...slots].filter(([n]) => !out.has(n));
	const covered = loose.filter(([, s]) => covers.some((t) => overlaps(s.at, t)));
	const taken = [...covers, ...loose.filter((e) => !covered.includes(e)).map(([, s]) => s.at)];
	for (const [n, s] of loose) out.set(n, s.at);
	for (const [n, s] of covered) {
		const p = free(taken, s.col, s.tall);
		out.set(n, p);
		taken.push(p);
	}
	return out;
}
