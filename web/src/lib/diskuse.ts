// Disk use (plan 0019 D8-D10): the view model of the Housekeeping page's Disk use card. Pure functions over the
// housekeeping.disk answer. A figure the server could not read is absent and says why: it is shown as "◌ Unknown",
// "◌ Not readable by ServerDock" or "◌ Not worked out", never as 0.
import { runAction } from './api';
import { sizeText } from './observe';

export type DiskFs = { total_bytes: number; used_bytes: number; free_bytes: number; reserved_bytes: number };
export type DiskRow = {
	key: string;
	of?: string;
	bytes?: number | null;
	at_least?: boolean;
	about?: boolean;
	reclaimable?: number | null;
	unknown_reason?: string;
	on_other_disk?: boolean;
	unknown_volumes?: number;
	note?: string;
};
export type DiskOther = { bytes?: number | null; at_most?: boolean; unknown_reason?: string; note?: string };
// housekeeping.disk is registered only when the server has Docker, so it is not in the OpenAPI golden: this type
// mirrors internal/deploy/diskuse.go (DiskUseOut).
export type DiskUse = { sampled_at: string; complete: boolean; disk?: DiskFs; rows: DiskRow[]; other: DiskOther };
export type ClearCacheOut = { removed: boolean; summary: string; was_bytes?: number | null };

export const getDiskUse = (server: string, signal?: AbortSignal) => runAction<DiskUse>('housekeeping.disk', server ? { server } : {}, signal);
export const clearBuildCache = () => runAction<ClearCacheOut>('builds.clear_cache', {});

/** Which group a row belongs to, and what it says. `check` is the command a person runs to look for themselves. */
export type Group = 'free' | 'kept' | 'foreign';
export type RowSpec = { key: string; group: Group; name: string; detail?: string; check?: string; action?: 'cleanup' | 'cache'; child?: string };

export const ROWS: RowSpec[] = [
	{ key: 'app_images_not_kept', group: 'free', name: 'Images ServerDock pulled and no longer needs', detail: 'No live or rollback version uses them. About this much: layers can be shared.', action: 'cleanup' },
	{ key: 'build_cache', group: 'free', name: "ServerDock's build cache", detail: 'The next git build is slower; nothing else changes.', action: 'cache' },
	{ key: 'data', group: 'kept', name: "ServerDock's data directory", child: 'backups' },
	{ key: 'app_images_kept', group: 'kept', name: 'Images of live and rollback versions', detail: "Each service's Versions kept setting decides how many." },
	{ key: 'app_volumes', group: 'kept', name: "Your apps' volumes", detail: 'Removed only when you delete a service and choose to.' },
	{ key: 'other_images', group: 'foreign', name: 'Other Docker images', child: 'other_images_unused', check: 'docker image ls' },
	{ key: 'other_volumes', group: 'foreign', name: 'Other Docker volumes', child: 'other_volumes_unused', check: 'docker volume ls' },
	{ key: 'containers', group: 'foreign', name: "Containers' own files", child: 'containers_stopped', check: 'docker ps -as' },
	{ key: 'docker_build_cache', group: 'foreign', name: "Docker's build cache", child: 'docker_build_cache_reclaimable', check: 'docker builder du' },
	{ key: 'journal', group: 'foreign', name: 'System journal', check: 'journalctl --disk-usage' }
];
export const OTHER_CHECK = 'sudo du -xh / --max-depth=1';

export const rowOf = (d: DiskUse, key: string) => d.rows.find((r) => r.key === key);
const known = (n: number | null | undefined): n is number => typeof n === 'number' && n >= 0;

/** The size cell, never 0 for what is not known: "◌ Not readable by ServerDock", "◌ Unknown", "at least 4.8 GiB". */
export function sizeWords(r: { bytes?: number | null; at_least?: boolean; at_most?: boolean; about?: boolean; unknown_reason?: string } | undefined): string {
	if (!r) return '◌ Unknown';
	if (!known(r.bytes)) {
		const why = r.unknown_reason ?? '';
		if (/^not readable/i.test(why)) return '◌ Not readable by ServerDock';
		if (/^not worked out/i.test(why)) return '◌ Not worked out';
		if (/size not reported/i.test(why)) return '◌ Size not reported';
		return '◌ Unknown';
	}
	const s = sizeText(r.bytes);
	return r.at_least ? `at least ${s}` : r.at_most ? `at most ${s}` : r.about ? `about ${s}` : s;
}

/** The reason line under an unknown size (the words after "Not worked out: " for Other). */
export function unknownDetail(r: { bytes?: number | null; unknown_reason?: string } | undefined): string {
	if (!r || known(r.bytes) || !r.unknown_reason) return '';
	const why = r.unknown_reason.replace(/^not worked out:\s*/i, '');
	if (/^not readable/i.test(why)) return 'ServerDock may not read it';
	return why.charAt(0).toUpperCase() + why.slice(1) + '.';
}

/** The subtotal of a group's top-level rows: "at least X" when a figure is missing or capped, "at most X" for a capped remainder. */
export function subtotal(items: { bytes?: number | null; at_least?: boolean; at_most?: boolean }[]): string {
	let sum = 0;
	let partial = false;
	let atMost = false;
	for (const i of items) {
		if (!known(i.bytes)) partial = true;
		else {
			sum += i.bytes;
			if (i.at_least) partial = true;
			if (i.at_most) atMost = true;
		}
	}
	if (items.length === 0) return '';
	const s = sizeText(sum);
	return partial ? `at least ${s}` : atMost ? `at most ${s}` : s;
}

/** The top line: 88 % used, X free of Y. */
export function usedPercent(d: DiskFs): number {
	return d.total_bytes > 0 ? Math.round((d.used_bytes / d.total_bytes) * 100) : 0;
}
export const HIGH_PERCENT = 90;
export const WARN_PERCENT = 80;

export type Bar = { free: number; kept: number; foreign: number; empty: number };
/** The stacked bar's widths in percent of the disk, from the known figures only. */
export function barWidths(fs: DiskFs, free: number, kept: number, foreign: number): Bar {
	const t = fs.total_bytes || 1;
	const pct = (n: number) => Math.max(0, Math.min(100, (n / t) * 100));
	let f = pct(free);
	let k = pct(kept);
	let o = pct(foreign);
	const e = pct(fs.free_bytes);
	const over = f + k + o + e - 100;
	if (over > 0) {
		// Estimates (shared layers) can add up to more than the disk: scale the used parts down, never the free part.
		const scale = Math.max(0, 100 - e) / (f + k + o || 1);
		f *= scale;
		k *= scale;
		o *= scale;
	}
	return { free: f, kept: k, foreign: o, empty: e };
}
