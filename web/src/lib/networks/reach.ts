// Who can reach whom (plan 0053 D5): the same rule as the server's `reaches`, held to the same table by both tests. Pure.
export type Member = { project: string; service: string };
export type Net = { shared: boolean; members: Member[] };

const has = (n: Net, m: Member) => n.members.some((x) => x.project === m.project && x.service === m.service);

/**
 * Whether two services reach each other: both on their project's network (in no network of their own), or in one
 * network together. A shared network does not take a service off its project network.
 */
export function reaches(a: Member, b: Member, nets: Net[]): boolean {
	const onDefault = (m: Member) => !nets.some((n) => !n.shared && has(n, m));
	if (a.project === b.project && onDefault(a) && onDefault(b)) return true;
	return nets.some((n) => has(n, a) && has(n, b));
}

/** What may be said about a pair. */
export type Cell = 'yes' | 'no' | 'not_yet' | 'not_certain';
export const CELL_WORD: Record<Cell, string> = { yes: 'Yes', no: 'No', not_yet: 'May still reach', not_certain: 'Not certain' };
export type Known = { name: string; pending?: boolean; doubt?: string };
export type Verdict = { cell: Cell; why: string };

/**
 * A "No" is said only when it is applied and nothing is known that breaks it; otherwise "Not yet" or "Not certain", with
 * the reason in words. `doubt` is about the whole server. The project page and the service page both use this.
 */
export function verdict(reachable: boolean, a: Known, b: Known, doubt = ''): Verdict {
	if (reachable) return { cell: 'yes', why: '' };
	const waiting = [a, b].filter((s) => s.pending).map((s) => s.name);
	if (waiting.length) return { cell: 'not_yet', why: `The change is not applied to ${waiting.join(' and ')} yet.` };
	const why = doubt || a.doubt || b.doubt;
	if (why) return { cell: 'not_certain', why: why.endsWith('.') ? why : `${why}.` };
	return { cell: 'no', why: '' };
}
