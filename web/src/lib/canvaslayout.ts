// Where the cards of a canvas stand (plan 0051 D1). Pure, so node can test it.
import { columnsOf, type Link } from './projectgraph.ts';

export type Point = { x: number; y: number };
export type CardPosition = Point & { service: string };
export const CARD_W = 272;
export const CARD_H = 208;
const COL = CARD_W + 112;
const ROW = CARD_H + 48;
/** A column of services without links is cut here, so that many of them make a board and not a tower. */
const TALL = 5;

const overlaps = (a: Point, b: Point) => Math.abs(a.x - b.x) < CARD_W + 16 && Math.abs(a.y - b.y) < CARD_H + 16;

/** A saved place is kept. A service without one goes to the first free place, in the order of columnsOf: what uses something
 *  stands to its left. */
export function place(names: string[], links: Link[], saved: Map<string, Point>): Map<string, Point> {
	const out = new Map<string, Point>();
	const taken: Point[] = [];
	for (const n of names) {
		const p = saved.get(n);
		if (p) {
			out.set(n, p);
			taken.push(p);
		}
	}
	const { columns, alone } = columnsOf(names, links);
	const free = (col: number, tall: number) => {
		for (let c = col, row = 0; ; row++) {
			if (row >= tall) [c, row] = [c + 1, 0];
			const p = { x: c * COL, y: row * ROW };
			if (!taken.some((t) => overlaps(p, t))) return p;
		}
	};
	const add = (n: string, col: number, tall: number) => {
		if (out.has(n)) return;
		const p = free(col, tall);
		out.set(n, p);
		taken.push(p);
	};
	columns.forEach((list, col) => list.forEach((n) => add(n, col, Infinity)));
	for (const n of alone) add(n, columns.length, Math.max(TALL, Math.ceil(Math.sqrt(alone.length))));
	return out;
}
