// The words of a compose.DiffView (plan 0045): what a Compose file changes, in previews.compose_diff and in
// compose.check. Every name and text in it is written by whoever wrote the file: it is rendered as text only.
import type { components } from './api-types';

export type DiffView = NonNullable<components['schemas']['PreviewsComposeDiffOutput']['diff']>;
export type DiffService = DiffView['services'][number];
export type DiffField = DiffService['fields'][number];
export type ComposeDiffOut = components['schemas']['PreviewsComposeDiffOutput'];

const FIELDS: Record<string, string> = {
	source: 'Source', image: 'Image', command: 'Command', entrypoint: 'Entrypoint', ports: 'Other published ports', public_port: 'Published web port',
	container_port: 'Container port', volume: 'Volume', memory_mb: 'Memory limit (MB)', cpus_milli: 'CPU limit (thousandths of a CPU)', user: 'User',
	working_dir: 'Working directory', stop_grace_s: 'Stop grace period (seconds)', no_new_privileges: 'No-new-privileges', init: 'Init process',
	shm_mb: 'Shared memory (MB)', healthcheck: 'Health check', replicas: 'Copies', env_file: 'Env files', env: 'Variable', depends_on: 'Start order (depends_on)'
};

/** A field this page does not know yet is named as the server names it. */
export function fieldWords(f: DiffField): string {
	const words = FIELDS[f.field] ?? f.field;
	if (!f.name) return words;
	return f.field === 'volume' ? `${words} at ${f.name}` : `${words} ${f.name}`;
}

const CHANGES: Record<string, string> = { added: 'added', removed: 'removed', changed: 'changed', not_compared: 'not compared' };
/** What could not be compared because a variable is missing was not looked at either: it is said so. */
export const changeWords = (f: DiffField) => (f.change === 'not_compared' && f.depends_on_variable ? 'not checked' : (CHANGES[f.change] ?? f.change));

export function serviceWords(s: DiffService): string {
	if (s.status === 'removed') return 'removed: the file no longer lists it. Nothing is deleted by that.';
	if (s.status === 'not_compared') return 'not compared: nothing is known to differ, but not everything could be compared.';
	const base = s.base === 'applied' ? ' Compared with the last applied file.' : s.base === 'settings' ? ' Compared with the app as it is now, because no file was applied.' : '';
	return `${CHANGES[s.status] ?? s.status}.${base}`;
}
