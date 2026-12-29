// The networks of plan 0053: the types from the OpenAPI golden, the reads and the words the pages share.
import type { components } from '../api-types';
import { ApiError, runAction, type ActionCall } from '../api';

type S = components['schemas'];
export type ProjectNetworks = S['ProjectsNetworksOutput'];
export type Service = ProjectNetworks['services'][number];
export type Network = ProjectNetworks['networks'][number];
export type Change = S['NetworksSaveOutput'];
export type TestResult = S['NetworksTestOutput'];
export type DockerNetworks = S['DockerNetworksOutput'];

export const readNetworks = (project: string, signal?: AbortSignal) => runAction<ProjectNetworks>('projects.networks', { project }, signal);

/** "a", "a and b", "a, b and c". */
export const list = (a: string[]) => (a.length > 1 ? `${a.slice(0, -1).join(', ')} and ${a.at(-1)}` : (a[0] ?? ''));

/** What the refusal confirm_reach lists, or undefined for any other error. */
export const toConfirm = (e: unknown) => (e instanceof ApiError && e.code === 'confirm_reach' ? (e.names ?? []) : undefined);

/**
 * Runs a change. When the server says what it would open or close, `ask` shows that and a yes sends it back unchanged.
 * Undefined: not done, the person said no.
 */
export async function change(call: (confirm?: string[]) => ActionCall, ask: (lines: string[]) => Promise<boolean>): Promise<Change | undefined> {
	let confirm: string[] | undefined;
	for (let asked = 0; ; asked++) {
		try {
			return await runAction<Change>(...call(confirm));
		} catch (e) {
			const lines = toConfirm(e);
			// Asked twice: what it changes is another thing by now, and the person reads that too.
			if (!lines || asked > 1) throw e;
			if (!(await ask(lines))) return undefined;
			confirm = lines;
		}
	}
}

/** The lines a change is confirmed with, grouped for reading. */
export function grouped(lines: string[]) {
	const ends = (...e: string[]) => lines.filter((l) => e.some((x) => l.endsWith(x)));
	const stop = ends(' can no longer reach each other', ' will not reach the internet');
	const start = ends(' will reach each other', ' will reach the internet');
	return { stop, start, other: lines.filter((l) => !stop.includes(l) && !start.includes(l)) };
}

/** What is said after a change: saved, and what has not reached the containers yet. `parted`: something was closed. */
export function saved(c: Change, parted: boolean): string {
	const p = c.pending ?? [];
	if (!p.length) return parted ? 'Saved and applied, without a restart. Connections between services that were parted are closed.' : 'Saved and applied, without a restart.';
	return `Saved, but not applied yet: ${p.map((x) => `${x.project}/${x.service} (${x.message})`).join('; ')}.`;
}

/** The Internet cell of one service. Unknown is "unknown". */
export function internet(s: Service): string {
	switch (s.internet) {
		case 'no':
			return 'No';
		case 'not_applied':
			return 'Not applied yet';
		case 'unknown':
			return 'Unknown';
		case 'through':
			return `Through ${s.through}`;
		default:
			return 'Yes';
	}
}
