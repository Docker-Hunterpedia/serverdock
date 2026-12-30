// "Load data" (plan 0057): a dump into a database, or files into a volume.
import { runAction } from './api';
import type { components } from './api-types';
import { absolute } from './time';

export type Load = NonNullable<components['schemas']['LoadsGetOutput']['load']>;

/** What the first reading of the file found. */
export type Findings = {
	empty?: boolean;
	version?: string;
	unpacked?: number;
	tables?: string[];
	databases?: string[];
	warnings?: string[];
	volume?: { names: string[]; entries: number; bytes: number; top?: string; owner?: string };
};

export type Report = {
	tables?: number;
	keys?: number;
	expired?: number;
	count_unknown?: boolean;
	append_only_was_on?: boolean;
	sign_in_unchecked?: boolean;
	new_accounts?: string[];
	changed_accounts?: string[];
	gone_accounts?: string[];
	new_databases?: string[];
	lists_unknown?: boolean;
	not_started?: string[];
};

export type Outside = { port: number };
export type Stopped = { service: number; ref: string };

export const lastLoad = (service: string, volume: string | undefined, signal?: AbortSignal) =>
	runAction<components['schemas']['LoadsGetOutput']>('loads.get', volume ? { service, volume } : { service }, signal).then((o) => o.load ?? undefined);

/** How the load went, in one line: what a Refresh announces. */
export function loadLine(l: Load): string {
	if (l.put_back) return `The backup from ${absolute(l.put_back)} was put back.`;
	if (l.state === 'running') return `${l.name} is still loading.`;
	if (l.state === 'done') return `${l.name} was loaded.`;
	if (l.state === 'incomplete') return `Loading ${l.name} failed. The database is incomplete.`;
	return l.state === 'failed' && l.message !== 'cancelled' ? `Loading ${l.name} failed.` : '';
}

/** How to make the file, by engine. */
export const DUMP_HELP: Record<string, string> = {
	postgres: 'pg_dump -Fc -d <database> -f dump.pgc',
	mysql: 'mysqldump --single-transaction --routines --triggers --no-tablespaces <database> > dump.sql',
	redis: 'redis-cli --rdb dump.rdb',
	mongodb: 'mongodump --db=<database> --archive=dump.archive --gzip'
};

/** What the job is doing, in words. */
export function stageWords(stage: string | undefined): string {
	switch (stage) {
		case 'stopping':
			return 'Stopping the apps that use the database.';
		case 'closing':
			return 'Turning access from outside off.';
		case 'preparing':
			return 'Preparing the database.';
		case 'loading':
			return 'Loading the file.';
		case 'exchanging':
		case 'loaded':
		case 'cleared':
			return 'Finishing.';
		default:
			return 'Waiting to start, or taking the backup first.';
	}
}

/** What a finished load says it found, one sentence each. */
export function countLines(r: Report): string[] {
	const out: string[] = [];
	if (r.keys) out.push(`Redis holds ${r.keys} ${r.keys === 1 ? 'key' : 'keys'} of the file.${r.expired ? ` ${r.expired} had expired and were left out.` : ''}`);
	else if (r.expired) out.push('All keys had expired.');
	if (r.tables) out.push(`Tables or collections after the load: ${r.tables}.`);
	if (r.count_unknown) out.push('ServerDock cannot tell whether everything arrived: nothing is there, and the file could not be looked into.');
	if (r.append_only_was_on) out.push('The append-only file was switched on by hand. It is off now, as after every restart.');
	return out;
}
