import status from '../data/status.json';

/** done: closed. built: built and merged, but its reviews or real-host checks are still open. next: not built yet. */
export interface Milestone { id: string; title: string; state: 'done' | 'built' | 'next'; }
/** A published release. null until v0.1.0 is published: every "not released" notice on the site hangs on it (plan 0024 D7). */
export interface Release { version: string; date: string; key_ids: string[]; tested?: { os: string; arch: string }[]; minutes_to_panel?: number; }
export const STATUS = status as Omit<typeof status, 'release'> & { milestones: Milestone[]; release: Release | null };
export const RELEASE: Release | null = STATUS.release;
export const RELEASED = RELEASE !== null;
export const DONE = STATUS.milestones.filter((m) => m.state === 'done');
export const BUILT = STATUS.milestones.filter((m) => m.state === 'built');
export const NEXT = STATUS.milestones.filter((m) => m.state === 'next');

/** The roadmap columns, by state. A column with no milestone is left out, so nothing is shown as an empty promise. */
export function roadColumns(): { key: 'done' | 'built' | 'next'; title: string; items: Milestone[] }[] {
	const all: Milestone[] = STATUS.milestones;
	if (!all.some((m) => m.id === STATUS.early_usable)) throw new Error(`status.json: early_usable ${STATUS.early_usable} is not a milestone`);
	return [
		{ key: 'done' as const, title: 'Done', items: all.filter((m) => m.state === 'done') },
		{ key: 'built' as const, title: 'Built, not closed', items: all.filter((m) => m.state === 'built') },
		{ key: 'next' as const, title: 'Next', items: all.filter((m) => m.state === 'next') },
	].filter((c) => c.items.length > 0);
}
