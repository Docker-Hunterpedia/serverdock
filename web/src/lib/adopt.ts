// Adopting containers that already run (plan 0044, D6): the types of the four actions and the words both pages share.
import type { components } from './api-types';

type S = components['schemas'];
export type Plan = S['AdoptPlanOutput'];
export type PlanService = Plan['services'][number];
export type PlanCommand = NonNullable<PlanService['commands']>[number];
export type Adoption = S['AdoptListOutput']['adoptions'][number];
export type StartInput = S['AdoptStartInput'];

export const fieldWord = (field: string) => (field === 'healthcheck' ? 'health check' : field);
export const COMMANDS_READABLE = 'Commands are stored readable: everybody who can read the app sees them, AI clients included. Move a password into a variable.';
export const MANUAL_WAY_BACK = 'The commands that start the old app by hand are in adoptions/ in ServerDock’s data directory.';

export function size(n: number | undefined | null): string {
	if (n === undefined || n === null) return 'size not known';
	if (n < 1_000_000) return `at least ${Math.ceil(n / 1000)} kB`;
	return n < 1_000_000_000 ? `at least ${Math.round(n / 1_000_000)} MB` : `at least ${(n / 1_000_000_000).toFixed(1)} GB`;
}
