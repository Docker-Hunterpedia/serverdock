// The Services list's own logic (plan 0020 D1): the filter, the project summaries and the per-browser collapsed
// state. Pure and free of the app's imports, so node can test it (scripts/serviceslist.test.mjs).

export type Filter = 'all' | 'attention' | 'deploying' | 'notdeployed';

export type Row = {
	service: string;
	project: string;
	name: string;
	image_ref: string;
	state: string;
	instances?: { state: string }[];
	oom?: unknown;
	restore_held?: boolean;
	last_deploy?: { status: string } | null;
};

export const isDeploying = (s: Row) => s.last_deploy?.status === 'running' || s.last_deploy?.status === 'queued';

/** Case-insensitive match of the service name or its image reference; an empty query matches everything. */
export function matchesQuery(s: Pick<Row, 'name' | 'image_ref'>, q: string): boolean {
	const n = q.trim().toLowerCase();
	return n === '' || s.name.toLowerCase().includes(n) || s.image_ref.toLowerCase().includes(n);
}

/** `attention` is the Overview's rule (attentionOf), so the two pages agree. */
export function matchesFilter<T extends Row>(s: T, f: Filter, attention: (s: T) => boolean): boolean {
	switch (f) {
		case 'attention':
			return attention(s);
		case 'deploying':
			return isDeploying(s);
		case 'notdeployed':
			return s.state === 'not_deployed';
		default:
			return true;
	}
}

import type { IconName } from './mark';
export type Pill = { key: string; symbol?: string; icon?: IconName; text: string; bad: boolean };

/** One pill per kind of state in a project. A problem pill (`bad`) has a heavy border in the page, so a collapsed
 *  project never hides a problem. Words carry the meaning; the symbols are decoration. */
export function projectPills(rows: Row[]): Pill[] {
	const n = (f: (s: Row) => boolean) => rows.filter(f).length;
	const out: Pill[] = [];
	const add = (key: string, symbol: string, count: number, text: (c: number) => string, bad = false) => {
		if (count > 0) out.push({ key, symbol, text: text(count), bad });
	};
	add('running', '●', n((s) => s.state === 'running' && !isDeploying(s)), (c) => `${c} running`);
	add('deploying', '…', n(isDeploying), (c) => `${c} deploying`);
	add('failed', '', n((s) => s.last_deploy?.status === 'failed'), (c) => `${c} failed ${c === 1 ? 'deploy' : 'deploys'}`, true);
	add('oom', '', n((s) => !!s.oom), (c) => `${c} out of memory`, true);
	add('held', '', n((s) => !!s.restore_held), (c) => `${c} held after a restore`, true);
	// Several containers with some of them running is its own kind: not "exited".
	const partly = (s: Row) => !!s.instances?.some((i) => i.state === 'running') && !s.instances.every((i) => i.state === 'running');
	add('partly', '', n(partly), (c) => `${c} partly running`, true);
	add('restarting', '', n((s) => s.state === 'restarting' && !partly(s)), (c) => `${c} restarting`, true);
	add('exited', '', n((s) => s.state === 'exited' && !partly(s)), (c) => `${c} exited`, true);
	add('missing', '', n((s) => s.state === 'missing' && !partly(s)), (c) => `${c} missing`, true);
	add('stopfailed', '', n((s) => s.state === 'stop_failed'), (c) => `${c} failed to stop`, true);
	add('startfailed', '', n((s) => s.state === 'start_failed'), (c) => `${c} failed to start`, true);
	add('stopping', '…', n((s) => s.state === 'stopping' || s.state === 'starting'), (c) => `${c} stopping or starting`);
	add('stopped', '■', n((s) => s.state === 'stopped'), (c) => `${c} stopped`);
	add('unknown', '◌', n((s) => s.state === 'unknown'), (c) => `${c} unknown`);
	add('notdeployed', '○', n((s) => s.state === 'not_deployed'), (c) => `${c} not deployed`);
	add('moved', '→', n((s) => s.state === 'moved'), (c) => `${c} moved`);
	return out;
}

export const COLLAPSED_KEY = 'sd-services-collapsed';
export const MAX_COLLAPSED = 100;

/** The collapsed projects kept in this browser. Unknown names are dropped; blocked or damaged storage means none. */
export function readCollapsed(known: string[], storage: Pick<Storage, 'getItem'> | undefined): Set<string> {
	try {
		const raw = storage?.getItem(COLLAPSED_KEY);
		const v: unknown = raw ? JSON.parse(raw) : [];
		if (!Array.isArray(v)) return new Set();
		const ok = new Set(known);
		return new Set(v.filter((x): x is string => typeof x === 'string' && ok.has(x)).slice(0, MAX_COLLAPSED));
	} catch {
		return new Set();
	}
}

/** Writes the collapsed names (at most 100); a failure is ignored (the choice then holds for this visit only). */
export function writeCollapsed(names: Iterable<string>, storage: Pick<Storage, 'setItem'> | undefined): void {
	try {
		storage?.setItem(COLLAPSED_KEY, JSON.stringify([...names].slice(0, MAX_COLLAPSED)));
	} catch {
		/* blocked storage */
	}
}

/** The status line for a filter: "Showing 2 of 5 services", or empty with no filter. */
export function showingText(shown: number, total: number, active: boolean): string {
	if (!active) return '';
	if (shown === 0) return 'No services match.';
	return `Showing ${shown} of ${total} ${total === 1 ? 'service' : 'services'}`;
}

type Grouped = { project: string; environment?: string; environment_of?: string };

/** The projects with the environments of a project directly after it (plan 0039): production first, then by name. */
export function environmentOrder<T extends Grouped>(groups: [string, T[]][]): [string, T[]][] {
	const key = ([project, rows]: [string, T[]]): [string, string] => (rows[0]?.environment_of ? [rows[0].environment_of, rows[0].environment ?? ''] : [project, '']);
	const by = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
	return [...groups].sort((a, b) => {
		const [x, xe] = key(a);
		const [y, ye] = key(b);
		return by(x, y) || by(xe, ye);
	});
}
