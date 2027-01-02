// Volume backups (plan 0042, B): the words for a copy and for a volume kept beside the one in use. The types come from OpenAPI.
import type { components } from './api-types';
import { size } from './databases';
import { absolute } from './time';

export type Volumes = components['schemas']['VolumesListOutput'];
export type Volume = Volumes['volumes'][number];
export type Spare = NonNullable<Volume['spares']>[number];
export type Restore = NonNullable<Volume['last_restore']>;
export type Copy = components['schemas']['VolumesBackupsOutput']['backups'][number];

export const MODE_WORDS: Record<string, string> = { stop: 'stopping the app', live: 'keeping it running' };
export const STOP_SAYS = 'The only choice that is always consistent. The app is down until the copy has been uploaded.';
/** Said for an app on an enrolled server (plan 0042, B7). */
export const remoteSays = 'Copies and restores pass through ServerDock and are much slower. One under 64 KB/s for 10 minutes is ended.';
export const LIVE_SAYS = 'No downtime. Files that change during the copy may be missing or damaged in it. Fine for uploads and pictures, not for a database.';

/** 95000 ms is "1 min 35 s". */
export function howLong(ms: number): string {
	const s = Math.max(1, Math.round(ms / 1000));
	return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min${s % 60 ? ` ${s % 60} s` : ''}`;
}

/** One copy in words: never "verified" for what is not. The label of a verified copy is the server's. */
export function copyWords(b: Copy): string {
	const state = b.state === 'verified' ? (b.label ?? 'Verified') : b.state === 'running' ? 'Running' : b.state === 'failed' ? 'Failed' : b.state === 'deleted' ? 'Deleted (retention)' : 'Unknown';
	const facts = [b.raw_bytes ? size(b.raw_bytes) : '', b.hold_ms ? `the app was down ${howLong(b.hold_ms)}` : ''].filter(Boolean).join(', ');
	return `Copy ${b.id} of ${absolute(b.started_at)}: ${state}${facts ? ` (${facts})` : ''}`;
}

/** What became of a restore between two reads of the list: the newest restore of each volume that moved on. */
export function restoreNews(before: Volumes | undefined, now: Volumes): string {
	if (!before) return '';
	return now.volumes
		.flatMap((v) => {
			const was = before.volumes.find((x) => x.name === v.name)?.last_restore;
			const is = v.last_restore;
			return is && (was?.state !== is.state || was.queued_at !== is.queued_at) ? [`${v.name}: ${restoreWords(is)}`] : [];
		})
		.join(' ');
}

/** The newest restore of a volume, in words that stay true after a reload. */
export function restoreWords(r: Restore): string {
	const what = r.backup ? `of copy ${r.backup}` : 'of a copy';
	if (r.state === 'waiting') return `Restore ${what}: waiting to start, queued ${absolute(r.queued_at)}. Choose Refresh to follow it.`;
	if (r.state === 'running') return `Restore ${what}: running${r.started_at ? ` since ${absolute(r.started_at)}` : ''}. Choose Refresh to follow it.`;
	const when = absolute(r.finished_at ?? r.queued_at);
	if (r.state === 'done') return `Restore ${what}: done ${when}.`;
	if (r.state === 'failed') return `Restore ${what}: failed ${when}. The volume in use was not changed.`;
	return `Restore ${what}: unknown.`;
}

/** Files a live copy could not read whole. The names are only sent to an administrator, at most five of them. */
export function changedWords(b: Copy): string {
	if (!b.changed_files) return '';
	const what = b.changed_files === 1 ? '1 file changed or could not be read while it was copied' : `${b.changed_files} files changed or could not be read while they were copied`;
	const names = b.changed_names ?? [];
	return names.length ? `${what}. ${names.length < b.changed_files ? 'Among them' : 'They are'}: ${names.join(', ')}` : what;
}

/** What a kept volume takes, as a copy measured it: nothing walks the files to find out. */
export function sizeWords(s: Spare): string {
	return s.size_bytes ? `Takes about ${size(s.size_bytes)}${s.size_at ? `, measured ${absolute(s.size_at)}` : ''}.` : 'Its size is unknown.';
}

const SPARE_STATE: Record<string, string> = { filling: 'Being filled', ready: 'Restored and ready', kept: 'Kept', failed: 'Failed', found: 'Found' };

// `reason` is why the row was made. On a kept volume it is the switch that set it aside: a kept one with 'restore' was
// in use before a restored copy took its place, and 'undo' is any switch back, not only of an upgrade.
function origin(s: Spare): string {
	if (s.state === 'kept' && s.reason === 'restore') return 'In use until a restored or loaded copy was switched in';
	if (s.state === 'kept' && s.reason === 'undo') return 'In use until another volume was switched in';
	if (s.reason === 'load') return 'Loaded from a file';
	if (s.reason === 'restore') return s.backup ? `Restored from copy ${s.backup}` : 'Restored from a copy';
	return s.reason === 'upgrade' ? 'From an upgrade' : 'Found earlier';
}

export const spareState = (s: Spare): string => (s.state === 'ready' && s.reason === 'load' ? 'Loaded and ready' : (SPARE_STATE[s.state] ?? s.state));

/** State and origin, to tell one volume from another before it is deleted: "Kept. Restored from copy 3." */
export function spareKind(s: Spare): string {
	return `${spareState(s)}. ${origin(s)}.`;
}

/** Why a volume exists beside the one in use. */
export function spareWhy(s: Spare): string {
	if (s.state === 'failed') return `${s.reason === 'load' ? 'A load' : 'A restore or upgrade'} that did not finish made it. It is removed by itself.`;
	if (s.state === 'filling') return `${s.reason === 'load' ? 'A load' : 'A restore'} is filling it. It cannot be used yet.`;
	if (s.state === 'found') return 'ServerDock’s records do not know it, and it may hold newer data than the volume in use.';
	const from = origin(s);
	return s.state === 'ready' ? `${from}. It is not in use until you switch to it.` : `${from}. It is kept so that you can go back: ServerDock never deletes it by itself.`;
}
