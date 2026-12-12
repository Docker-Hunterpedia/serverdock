// Databases, backups and Compose stacks (plan 0008): the types come from the OpenAPI golden.
import type { components } from './api-types';
import { runAction } from './api';
import type { Mark } from './mark';

type Schemas = components['schemas'];

export type Database = Schemas['DatabasesListOutput']['databases'][number];
export type CreateDatabaseInput = Schemas['DatabasesCreateInput'];
export type CreateDatabaseOutput = Schemas['DatabasesCreateOutput'];
export type BackupList = Schemas['BackupsListOutput'];
export type Backup = BackupList['backups'][number];
export type Restore = BackupList['restores'][number];
export type Target = Schemas['BackupsTargetGetOutput'];
export type TargetInput = Schemas['BackupsTargetSetInput'];
export type TargetTest = Schemas['BackupsTargetTestOutput'];
export type ScheduleOutput = Schemas['BackupsScheduleSetOutput'];
export type Queued = Schemas['BackupsRunOutput'];
export type StackInput = Schemas['ComposeCheckInput'];
export type StackCheck = Schemas['ComposeCheckOutput'];
export type StackDeploy = Schemas['ComposeDeployOutput'];

export const DATABASES_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/plans/0008-m6-compose-databases-backups.md';
export const COMPOSE_APPLIED_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/first-deploy.md#how-compose-files-are-applied';
export const COMPOSE_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/decisions/0014-compose.md';

export const listDatabases = (signal?: AbortSignal) => runAction<{ databases: Database[] }>('databases.list', {}, signal).then((r) => r.databases);

export const ENGINES: { id: 'postgres' | 'mysql' | 'redis'; label: string }[] = [
	{ id: 'postgres', label: 'PostgreSQL' },
	{ id: 'mysql', label: 'MySQL' },
	{ id: 'redis', label: 'Redis' }
];

export const engineLabel = (e: string) => ENGINES.find((x) => x.id === e)?.label ?? e;

/** A backup's state as a glyph and a word: never colour alone, and unknown is said as unknown. */
export function backupState(s: string): Mark & { tone: 'normal' | 'strong' | 'dashed' } {
	switch (s) {
		case 'verified':
			return { symbol: '✓', word: 'Verified', tone: 'normal' };
		case 'running':
			return { symbol: '◷', word: 'Running', tone: 'normal' };
		case 'failed':
			return { symbol: '✕', word: 'Failed', tone: 'strong' };
		case 'deleted':
			return { symbol: '–', word: 'Deleted (retention)', tone: 'normal' };
		case 'missing':
			return { symbol: '', word: 'Gone from the bucket', tone: 'normal' }; // drawn with its own SVG glyph on the page
		case 'succeeded':
			return { symbol: '✓', word: 'Restored', tone: 'normal' };
	}
	return { symbol: '?', word: 'Unknown', tone: 'dashed' };
}

export const kindWord = (k: string) => ({ scheduled: 'Scheduled', manual: 'Manual', pre_restore: 'Before a restore', pre_update: 'Before auto-update' })[k] ?? k;

/** Bytes for people: "unknown" when the size was not recorded, never 0 for unknown. */
export function size(n: number | undefined | null): string {
	if (!n || n < 0) return 'unknown';
	const units = ['B', 'KB', 'MB', 'GB', 'TB'];
	let v = n;
	let i = 0;
	while (v >= 1024 && i < units.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v < 10 && i > 0 ? v.toFixed(1) : Math.round(v)} ${units[i]}`;
}

export { PRESETS, presetOf, scheduleWords } from './schedule';
