// What can be freed on the server, for the menu in its head and for the Disk tab. Volumes and databases are never in this
// list. Each size is read when somebody looks, and one that could not be read says so.
import { ApiError, runAction } from '../api';
import { confirmText, readPreview, type Preview, type PruneResult } from '../docker';
import { clearBuildCache, getDiskUse, rowOf, type DiskUse } from '../diskuse';
import type { Cleanup } from '../observe';
import { readSettings, sizeOf, type HostSettings } from './jobs';
import type { Went } from './HostRun.svelte';
import { srv } from './current.svelte';

export type FreeId = 'images' | 'cache' | 'containers' | 'logs' | 'packages';
export type FreeItem = {
	id: FreeId;
	label: string;
	detail: string;
	effect: string;
	/** undefined while it is read; null: not known. */
	bytes?: number | null;
	/** Why it cannot be freed here now; empty: it can. */
	why: string;
	/** What it holds that is worth naming before it goes. */
	names?: string[];
};
const item = (id: FreeId, label: string, detail: string, effect: string): FreeItem => ({ id, label, detail, effect, why: '' });

export const free = $state({
	items: [
		item('images', 'Unused images', 'Old versions of your apps that no version you keep uses.', 'Going back to such a version pulls or builds its image again.'),
		item('cache', 'Build cache', 'Saved steps of earlier builds.', 'The next build of each app is slower.'),
		item('containers', 'Stopped containers', 'Containers that ServerDock did not make and that are not running.', 'Their last output and the files inside them are removed with them.'),
		item('logs', 'Old system logs', 'System logs older than 14 days.', 'Logs of the last 14 days stay.'),
		item('packages', 'Package cache', 'Downloaded update files that are already installed.', 'They are downloaded again only when needed.')
	],
	reading: false,
	/** What was read, for the Disk tab. */
	disk: undefined as DiskUse | undefined,
	settings: undefined as HostSettings | undefined
});
const of = (id: FreeId) => free.items.find((i) => i.id === id)!;
let prune: Preview | undefined;
let asked = 0;

const cannot = (e: unknown) => (e instanceof ApiError ? e.message : 'Could not be read.');
function set(id: FreeId, bytes: number | null | undefined, why = '', names?: string[]) {
	Object.assign(of(id), { bytes: bytes ?? null, why: why || (bytes === 0 ? 'There is nothing to free.' : ''), names });
}

export async function readFree(signal?: AbortSignal): Promise<void> {
	const mine = ++asked;
	free.reading = true;
	const ours = () => mine === asked && !signal?.aborted;
	const each = <T,>(p: Promise<T>, ok: (v: T) => void, no: (why: string) => void) =>
		p.then(
			(v) => ours() && ok(v),
			(e) => ours() && no(cannot(e))
		);
	await Promise.all([
		each(
			runAction<Cleanup>('cleanup.preview', {}, signal),
			(c) => set('images', c.images.length ? c.images_bytes : 0, c.skipped ?? ''),
			(why) => set('images', null, why)
		),
		each(
			getDiskUse('', signal),
			(d) => {
				free.disk = d;
				const r = rowOf(d, 'build_cache');
				set('cache', r?.bytes, typeof r?.bytes === 'number' ? '' : (r?.unknown_reason ?? 'Its size could not be read.'));
			},
			(why) => {
				free.disk = undefined;
				set('cache', null, why);
			}
		),
		each(
			readPreview('containers', '', signal),
			(p) => {
				prune = { ...p, items: p.items.filter((i) => i.preselect) };
				const n = prune.items.length;
				set('containers', n ? prune.items.reduce((a, i) => a + (i.bytes ?? 0), 0) : 0, '', prune.items.map((i) => i.label));
				if (n) of('containers').why = ''; // one that holds no files of its own can still go
			},
			(why) => {
				prune = undefined;
				set('containers', null, why);
			}
		),
		srv.jobs && srv.jobs.state !== 'on'
			? Promise.resolve().then(() => {
					free.settings = undefined;
					for (const id of ['logs', 'packages'] as const) set(id, null, 'This needs the server buttons, which are not on.');
				})
			: each(
					readSettings(signal),
					(s) => {
						free.settings = s;
						// The journal's whole size: how much of it is older than 14 days is not known before.
						set('logs', s.read ? s.journal_bytes : null, s.read ? '' : 'Its size could not be read.');
						set('packages', s.read ? s.package_cache_bytes : null, s.read ? '' : 'Its size could not be read.');
					},
					(why) => {
						free.settings = undefined;
						set('logs', null, why);
						set('packages', null, why);
					}
				)
	]);
	if (ours()) free.reading = false;
}

export const canFree = (i: FreeItem) => i.bytes !== undefined && !i.why;
export const freeable = () => free.items.filter(canFree);
export const freeTotal = () => freeable().reduce((a, i) => a + (i.bytes ?? 0), 0);
/** "up to 640 MB" for what is only known as a whole. */
export const freeSize = (i: FreeItem) => (i.bytes === undefined ? '…' : i.bytes === null ? 'Not known' : i.id === 'logs' && i.bytes > 0 ? `up to ${sizeOf(i.bytes)}` : sizeOf(i.bytes));

/** Removes one of them. The words an action wants typed are sent as they are: the dialog already named what goes. */
export async function release(id: FreeId): Promise<Went> {
	switch (id) {
		case 'images': {
			const out = await runAction<Cleanup>('cleanup.run', {}, undefined, 'images');
			if (out.skipped) throw new ApiError(409, 'skipped', out.summary);
			return out.summary;
		}
		case 'cache':
			return (await clearBuildCache()).summary;
		case 'containers': {
			if (!prune?.items.length) return 'There was nothing to remove.';
			const items = prune.items.map((i) => ({ ref: i.ref, fingerprint: i.fingerprint }));
			const out = await runAction<PruneResult>('docker.prune', { kind: 'containers', items }, undefined, confirmText('containers', items));
			if (out.stopped || out.unknown) throw new ApiError(409, out.unknown ? 'unknown' : 'stopped', out.summary);
			return out.summary;
		}
		case 'logs':
			return await runAction<{ job: number }>('host.disk_clean_logs');
		case 'packages':
			return await runAction<{ job: number }>('host.disk_clean_packages');
	}
}
