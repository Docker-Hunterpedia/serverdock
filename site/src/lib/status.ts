import status from '../data/status.json';

export interface Milestone { id: string; title: string; state: 'done' | 'next'; }
export const STATUS = status as typeof status & { milestones: Milestone[] };
export const DONE = STATUS.milestones.filter((m) => m.state === 'done');
export const NEXT = STATUS.milestones.filter((m) => m.state === 'next');
