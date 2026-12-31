// Databases, backups and Compose stacks (plan 0008): the types come from the OpenAPI golden.
import type { components } from './api-types';
import { runAction } from './api';
import type { Mark } from './mark';
import { docUrl } from './site';
import { absolute, relative } from './time';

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
export const LOCKED_BACKUP_URL = docUrl('guides/databases/#when-a-backup-waits-for-a-locked-table');
/** The first words of a backup's reason when it gave up on a locked table (the server's constant). */
export const LOCK_WAIT = 'the backup failed: the dump waited 30 minutes for a locked table and gave up.';
export const COMPOSE_APPLIED_URL = docUrl('guides/first-deploy/#how-compose-files-are-applied');
export const COMPOSE_DOCS_URL = docUrl('compose-support/');
export const FOLDER_DATA_DOCS_URL = docUrl('guides/first-deploy/#put-your-folders-data-into-the-new-volume');

export type DatabaseList = Schemas['DatabasesListOutput'];
/** MongoDB or ClickHouse as this server can have it (plan 0042, C): what it needs, and why not where it cannot. */
export type EngineOffer = DatabaseList['engines'][number];
export const listEngines = (signal?: AbortSignal) => runAction<DatabaseList>('databases.list', {}, signal).then((r) => r.engines);

export const listDatabases = (signal?: AbortSignal) => runAction<{ databases: Database[] }>('databases.list', {}, signal).then((r) => r.databases);

export const ENGINES: { id: string; label: string }[] = [
	{ id: 'postgres', label: 'PostgreSQL' },
	{ id: 'mysql', label: 'MySQL' },
	{ id: 'redis', label: 'Redis' },
	{ id: 'mongodb', label: 'MongoDB' },
	{ id: 'clickhouse', label: 'ClickHouse' }
];
/** The engines every server can have; the others are asked for, with their conditions. */
export const PLAIN_ENGINES = ENGINES.slice(0, 3);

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
			return { symbol: '', word: 'Gone from the target', tone: 'normal' }; // drawn with its own SVG glyph on the page
		case 'succeeded':
			return { symbol: '✓', word: 'Restored', tone: 'normal' };
	}
	return { symbol: '?', word: 'Unknown', tone: 'dashed' };
}

export const kindWord = (k: string) => ({ scheduled: 'Scheduled', manual: 'Manual', token: 'By an API token', pre_restore: 'Before a restore', pre_update: 'Before auto-update' })[k] ?? k;

/** The newest restore test in a sentence (plan 0038 G): what was read back, or why it failed. */
export function testWords(t: BackupList['restore_test'], now: number): string {
	if (!t) return 'Restore never tested.';
	if (t.state === 'running') return `Restore test running since ${absolute(t.started_at)}.`;
	if (t.state === 'not_run') return `Restore test did not run ${relative(t.finished_at, now)} (${absolute(t.finished_at)}): ${t.detail}. This says nothing about the backup.`;
	return `Restore test ${t.state === 'passed' ? 'passed' : 'failed'} ${relative(t.finished_at, now)} (${absolute(t.finished_at)}): ${t.detail}`;
}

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

export type StackChange = StackCheck['services'][number]['changes'][number];

/** A setting of the second apply in words. */
export function settingWords(setting: string): string {
	if (setting.startsWith('env.')) return `variable ${setting.slice(4)}`;
	if (setting.startsWith('volume:')) return `volume at ${setting.slice(7)}`;
	const words: Record<string, string> = {
		service: 'the deleted service', source: 'the source', container_port: 'container port', public_port: 'published port', stop_grace_s: 'stop grace period (seconds)',
		memory_mb: 'memory limit (MB)', cpus_milli: 'CPU limit (thousandths of a CPU)', no_new_privileges: 'no-new-privileges', working_dir: 'working directory',
		shm_mb: 'shared memory (MB)', healthcheck: 'health check', replicas: 'copies', health: 'what a deploy waits for'
	};
	return words[setting] ?? setting;
}

/** The words of the two answers to a conflict. */
export const choiceWords = (setting: string, use: string, note = '', template = false) => {
	if (setting === 'service') return use === 'keep' ? 'Leave it out' : 'Create it again, empty';
	if (use === 'keep') return "Keep the app's";
	// A variable of an env file that was not pasted: the file's side is that it is not there.
	if (note.includes('was not pasted')) return note.includes('may not be') ? 'Use the pasted value' : 'Remove it';
	return note.startsWith('no value') ? 'Leave it empty' : template ? "Use the template's" : "Use the file's";
};
