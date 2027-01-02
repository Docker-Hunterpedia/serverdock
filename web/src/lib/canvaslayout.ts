// Where the cards of a canvas stand (plan 0051 D1). Pure, so node can test it.
import { columnsOf, type Link } from './projectgraph.ts';

export type Point = { x: number; y: number };
export type CardPosition = Point & { service: string };
export const CARD_W = 272;
export const CARD_H = 208;
/** A column of services without links is cut here, so that many of them make a board and not a tower. */
const TALL = 5;
/** The zoom below which the words of a card are hard to read: a board that would need less is wrapped. */
const READABLE = 0.8;

/** A saved place is kept. A service without one has the place it would have if nothing were saved, in the order of
 *  columnsOf (what uses something stands to its left), so saving one card moves no other. It looks for a free place only
 *  when a saved card covers its own; the card being held covers none. With `room`, the size of the board on the screen,
 *  columns that would only fit there in small print are wrapped into rows. A saved place never depends on it. */
export function place(names: string[], links: Link[], saved: Map<string, Point>, held = '', cell = { w: CARD_W, h: CARD_H }, room?: { w: number; h: number }): Map<string, Point> {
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

	// How many columns stand side by side. The rest go below, as further rows of columns.
	const tall: number[] = [];
	for (const { at } of slots.values()) tall[at.x / COL] = Math.max(tall[at.x / COL] ?? 0, at.y / ROW + 1);
	const bands = (per: number) => Array.from({ length: Math.ceil(tall.length / per) }, (_, i) => Math.max(...tall.slice(i * per, (i + 1) * per)));
	const zoom = (per: number) => Math.min(1, room!.w / (per * COL - (COL - cell.w)), room!.h / (bands(per).reduce((a, b) => a + b, 0) * ROW - (ROW - cell.h)));
	let per = tall.length;
	if (room && per > 1 && zoom(per) < READABLE) for (let p = per - 1; p > 0; p--) if (zoom(p) > zoom(per)) per = p;
	const wrapped = per < tall.length;
	if (wrapped) {
		const rows = bands(per);
		for (const s of slots.values()) {
			const col = s.at.x / COL;
			const above = rows.slice(0, Math.floor(col / per)).reduce((a, b) => a + b, 0);
			s.at = { x: (col % per) * COL, y: s.at.y + above * ROW };
		}
	}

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
		let p = s.at;
		if (wrapped) while (taken.some((t) => overlaps(p, t))) p = { x: p.x, y: p.y + ROW };
		else p = free(taken, s.col, s.tall);
		out.set(n, p);
		taken.push(p);
	}
	return out;
}
