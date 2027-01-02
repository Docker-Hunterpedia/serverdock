// Needs attention on the projects page: folding the card, and hiding a line, are this browser's choice. A line is hidden
// by its text too, so it is back when the problem changes, and forgotten once the problem is gone (it shows if it returns).
const KEY = 'sd-attention';
type Kept = { folded: boolean; hidden: string[] };
const read = (): Kept => {
	try {
		const k = JSON.parse(localStorage.getItem(KEY) ?? '{}');
		return { folded: k.folded === true, hidden: Array.isArray(k.hidden) ? k.hidden.filter((x: unknown) => typeof x === 'string') : [] };
	} catch {
		return { folded: false, hidden: [] };
	}
};
export const attention: Kept = $state(read());
function keep() {
	try {
		localStorage.setItem(KEY, JSON.stringify(attention));
	} catch {
		/* blocked storage: applied now, not remembered */
	}
}
type Line = { key: string; text: string };
const idOf = (e: Line) => `${e.key}|${e.text}`;
export const isHidden = (e: Line) => attention.hidden.includes(idOf(e));
export function hideLine(e: Line) {
	attention.hidden = [...attention.hidden, idOf(e)];
	keep();
}
export function showAll() {
	attention.hidden = [];
	attention.folded = false;
	keep();
}
export function fold(folded: boolean) {
	attention.folded = folded;
	keep();
}
/** After a complete read: what is no longer a problem is no longer hidden. */
export function forgetSolved(now: Line[]) {
	const ids = now.map(idOf), left = attention.hidden.filter((x) => ids.includes(x));
	if (left.length === attention.hidden.length) return;
	attention.hidden = left;
	keep();
}
