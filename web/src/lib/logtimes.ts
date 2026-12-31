// Logs by time (plan 0069): the fields are in UTC, the clock of the lines; To includes the second it names.

/** What a datetime-local field holds, read as UTC; undefined when empty or not a time. */
export function fieldTime(v: string): Date | undefined {
	if (!v) return;
	const d = new Date(v + 'Z');
	return Number.isNaN(d.getTime()) ? undefined : d;
}

const fieldValue = (ms: number) => new Date(ms).toISOString().slice(0, 19);

/** since and until as logs.search takes them: its end does not count, so the next full second is sent. */
export const timeParams = (from: Date | undefined, to: Date | undefined) => ({
	...(from ? { since: from.toISOString() } : {}),
	...(to ? { until: new Date(Math.floor(to.getTime() / 1000) * 1000 + 1000).toISOString() } : {})
});

/** The fields of a link's since and until; null when one of them is not a time. */
export function linkFields(since: string | null, until: string | null): { from: string; to: string } | null {
	const s = since ? Date.parse(since) : undefined;
	const u = until ? Date.parse(until) : undefined;
	if (Number.isNaN(s) || Number.isNaN(u)) return null;
	return { from: s === undefined ? '' : fieldValue(s), to: u === undefined ? '' : fieldValue(u - 1) };
}

/** "2026-12-23 14:02:07" of a line's time, in UTC. */
export const stamp = (iso: string) => iso.slice(0, 19).replace('T', ' ');

/** The time that was read: "from 14:02:00 to 14:05:00 UTC", with the days when they differ. */
export function span(from: Date | undefined, to: Date | undefined): string {
	const days = !!from && !!to && from.toISOString().slice(0, 10) !== to.toISOString().slice(0, 10);
	const at = (d: Date) => (days ? stamp(d.toISOString()) : d.toISOString().slice(11, 19));
	if (from && to) return `from ${at(from)} to ${at(to)} UTC`;
	if (from) return `from ${at(from)} UTC on`;
	return to ? `up to ${at(to)} UTC` : '';
}

/** The same for a person whose clock is not on UTC; '' on UTC or without a time. */
export function yourTime(from: Date | undefined, to: Date | undefined): string {
	const given = [from, to].filter((d) => !!d);
	if (!given.length || given.every((d) => d.getTimezoneOffset() === 0)) return '';
	const two = (n: number) => String(n).padStart(2, '0');
	const at = (d: Date) => {
		const day = d.getDate() === d.getUTCDate() ? '' : `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())} `;
		return `${day}${two(d.getHours())}:${two(d.getMinutes())}${d.getSeconds() ? ':' + two(d.getSeconds()) : ''}`;
	};
	if (from && to) return `That is ${at(from)} to ${at(to)} your time.`;
	return from ? `That is from ${at(from)} your time.` : `That is up to ${at(to!)} your time.`;
}

/** "4 min ahead", "40 s behind": how another server's clock differs, as services.get reports it. */
export const clockDiffers = (seconds: number) => {
	const n = Math.abs(seconds);
	return `${n < 120 ? `${n} s` : `${Math.round(n / 60)} min`} ${seconds > 0 ? 'ahead' : 'behind'}`;
};
