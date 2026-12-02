import status from '../data/status.json';

export interface Milestone { id: string; title: string; state: 'done' | 'next'; }
export const STATUS = status as typeof status & { milestones: Milestone[] };
export const DONE = STATUS.milestones.filter((m) => m.state === 'done');
export const NEXT = STATUS.milestones.filter((m) => m.state === 'next');

/** The three roadmap columns. "Next" is every open milestone up to and including the early usable version. */
export function roadColumns(): { done: Milestone[]; next: Milestone[]; later: Milestone[] } {
	const all: Milestone[] = STATUS.milestones;
	const open = all.filter((m) => m.state !== 'done');
	const at = open.findIndex((m) => m.id === STATUS.early_usable);
	if (at < 0) throw new Error(`status.json: early_usable ${STATUS.early_usable} is not an open milestone`);
	return { done: all.filter((m) => m.state === 'done'), next: open.slice(0, at + 1), later: open.slice(at + 1) };
}
