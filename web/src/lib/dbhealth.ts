// Database health (plan 0064 A): the answer of databases.health, and how its numbers are said.
import { bytes } from './explorer';

export type Finding = { text: string; try: string };
export type SlowQuery = { id: string; calls?: number; mean_ms?: number; max_ms: number; command?: string; at?: number; text?: string };
export type Running = { kind: string; seconds: number };
export type Reading = {
	connections?: number;
	max_connections?: number;
	size_bytes?: number;
	cache_hit_pct?: number;
	longest_query_s?: number;
	idle_transaction_s?: number;
	lock_waits?: number;
	memory_bytes?: number;
	memory_max_bytes?: number;
	evicted_keys?: number;
	running: Running[];
	slow: SlowQuery[];
	/** Slow queries are recorded and could not be read this time. */
	slow_unread?: boolean;
};
export type Health = {
	service: string;
	engine: string;
	unavailable?: string;
	read_at?: string;
	reading?: Reading;
	findings: Finding[];
	slow: { state?: 'on' | 'off' | 'unavailable' | ''; why?: string; can_turn_on?: boolean; can_turn_off?: boolean; can_reset?: boolean };
	/** Why nothing was read, when there is still something to do about it. */
	unread?: string;
	texts: boolean;
};

/** A number that the database did not give is said so, never shown as zero. */
export const NOT_HERE = 'Not available';

export function took(ms: number): string {
	if (ms < 1) return 'under 1 ms';
	if (ms < 1000) return `${Math.round(ms)} ms`;
	return `${(ms / 1000).toFixed(1)} s`;
}

export function lasted(s: number): string {
	if (s < 60) return `${s} s`;
	if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
	return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
}

export type Figure = { label: string; value: string; sub?: string; meter?: { value: number; max: number } };

/** The figures of one reading, those the engine has. */
export function figures(engine: string, r: Reading): Figure[] {
	const out: Figure[] = [];
	const known = <T>(v: T | undefined, say: (v: T) => string) => (v === undefined ? NOT_HERE : say(v));
	const { connections: used, max_connections: max } = r;
	out.push({
		label: engine === 'redis' ? 'Clients' : 'Connections',
		value: used === undefined || max === undefined ? NOT_HERE : `${used} of ${max}`,
		meter: used === undefined || !max ? undefined : { value: used, max }
	});
	if (engine === 'redis' || engine === 'mongodb') {
		const limit = r.memory_max_bytes;
		out.push({
			label: engine === 'redis' ? 'Memory' : 'Cache',
			value: known(r.memory_bytes, bytes),
			sub: limit === undefined ? undefined : limit === 0 ? 'no limit is set' : `of ${bytes(limit)}`,
			meter: r.memory_bytes === undefined || !limit ? undefined : { value: r.memory_bytes, max: limit }
		});
	}
	if (engine === 'redis') out.push({ label: 'Keys removed for space', value: known(r.evicted_keys, String), sub: 'since it started' });
	else {
		out.push({ label: 'Size', value: known(r.size_bytes, bytes) });
		out.push({ label: 'Cache hits', value: known(r.cache_hit_pct, (v) => `${v.toFixed(1)} %`), sub: 'reads answered from memory, without the disk' });
	}
	if (engine === 'postgres' || engine === 'mysql') {
		out.push({ label: 'Longest query now', value: known(r.longest_query_s, (v) => (v === 0 ? 'None' : lasted(v))) });
		out.push({ label: 'Waiting for a lock', value: known(r.lock_waits, String) });
	}
	return out;
}
