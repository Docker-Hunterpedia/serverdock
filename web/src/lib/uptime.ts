// Uptime checks (plan 0063): the words and the calls the Uptime page and the app's page share.
import type { components } from './api-types';
import { runAction } from './api';

type Schemas = components['schemas'];
export type Check = Schemas['UptimeListOutput']['checks'][number];
export type Detail = Schemas['UptimeGetOutput'];

export const listChecks = (signal?: AbortSignal) => runAction<Schemas['UptimeListOutput']>('uptime.list', {}, signal);
export const getCheck = (name: string, signal?: AbortSignal) => runAction<Detail>('uptime.get', { name }, signal);

/** A state is always a word with a mark, and unknown is never up or down. */
export function stateWord(c: Pick<Check, 'state' | 'paused'>): 'Up' | 'Down' | 'Paused' | 'Unknown' {
	if (c.paused) return 'Paused';
	return c.state === 'up' ? 'Up' : c.state === 'down' ? 'Down' : 'Unknown';
}

export const serverWord = (server: string | undefined) => server || 'this server';

export const EVERY: Record<number, string> = { 30: '30 seconds', 60: 'minute', 300: '5 minutes', 600: '10 minutes', 1800: '30 minutes' };

export const share = (v: number | null | undefined) => (v == null ? 'No data' : `${v >= 99.995 ? '100' : v.toFixed(2)} %`);
