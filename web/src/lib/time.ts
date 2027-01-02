/** An absolute time with its zone, "2026-11-20 14:02 UTC" (never "3 hours ago"). */
export function absolute(iso: string | number | Date | null | undefined): string {
	if (iso === null || iso === undefined || iso === '') return 'never';
	const d = new Date(typeof iso === 'number' ? iso * 1000 : iso);
	if (Number.isNaN(d.getTime()) || d.getUTCFullYear() < 2000) return 'unknown';
	return d.toISOString().slice(0, 16).replace('T', ' ') + ' UTC';
}

export const DAY_MS = 86_400_000;
export const daysUntil = (iso: string, now = Date.now()) => Math.floor((new Date(iso).getTime() - now) / DAY_MS);

/** A relative time, "2 h ago" (plan 0020 D1, the one exception to docs/ui.md's absolute times). It is computed from a
 *  fixed `now` (when the list was loaded), so it never ticks; callers always keep the full time next to it. */
export function relative(iso: string | number | Date | null | undefined, now: number): string {
	if (iso === null || iso === undefined || iso === '') return 'never';
	const t = new Date(typeof iso === 'number' ? iso * 1000 : iso).getTime();
	if (Number.isNaN(t) || new Date(t).getUTCFullYear() < 2000) return 'unknown';
	const min = Math.floor((now - t) / 60_000);
	if (min < 1) return 'just now'; // also a time a little in the future (clock skew)
	if (min < 60) return `${min} min ago`;
	const h = Math.floor(min / 60);
	if (h < 48) return `${h} h ago`;
	return `${Math.floor(h / 24)} days ago`;
}

/** "2 Jan, 05:36 UTC": for a narrow place where the year says nothing. */
export const shortUTC = (iso: string) => `${new Date(iso).toLocaleString('en-GB', { timeZone: 'UTC', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })} UTC`;
