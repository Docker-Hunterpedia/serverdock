// The data explorer's answers (plan 0047). Everything in them is other people's data: it is shown as text only, held
// by the page while it is open, and never stored or put into an address.
import type { components } from './api-types';

export type Tables = components['schemas']['ExplorerTablesOutput'];
export type Table = Tables['tables'][number];
export type Rows = components['schemas']['ExplorerRowsOutput'];
export type Cell = NonNullable<NonNullable<Rows['rows'][number]>[number]>;
export type Keys = components['schemas']['ExplorerKeysOutput'];
export type Key = Keys['keys'][number];
export type KeyOut = components['schemas']['ExplorerKeyOutput'];

export const PAGE = 50;
/** The last page that can be asked for: 10,000 rows deep. */
export const LAST_OFFSET = 10_000 - PAGE;

export function bytes(n: number): string {
	if (n < 1024) return `${n} byte${n === 1 ? '' : 's'}`;
	const units = ['KB', 'MB', 'GB', 'TB'];
	let v = n / 1024;
	let i = 0;
	while (v >= 1024 && i < units.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`;
}

export function ttl(ms: number): string {
	if (ms < 0) return 'does not expire';
	const s = Math.ceil(ms / 1000);
	if (s < 120) return `expires in ${s} seconds`;
	if (s < 7200) return `expires in ${Math.round(s / 60)} minutes`;
	if (s < 172_800) return `expires in ${Math.round(s / 3600)} hours`;
	return `expires in ${Math.round(s / 86_400)} days`;
}
