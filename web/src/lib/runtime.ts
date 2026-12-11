// The service page's Running now and Runtime cards (plan 0020 D2, D10, D11): pure helpers, node-testable.

/** "3 h 12 min", "12 min", "45 s", "2 days 4 h"; unknown when the start is missing or after the read time. */
export function uptime(startedAt: string | undefined, sampledAt: string): string {
	if (!startedAt) return 'unknown';
	const s = Math.floor((Date.parse(sampledAt) - Date.parse(startedAt)) / 1000);
	if (!Number.isFinite(s) || s < 0) return 'unknown';
	if (s < 60) return `${s} s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m} min`;
	const h = Math.floor(m / 60);
	if (h < 48) return `${h} h ${m % 60} min`;
	return `${Math.floor(h / 24)} days ${h % 24} h`;
}

/** Mebibytes for a memory figure: "212 MiB", "1.5 GiB"; never 0 for unknown. */
export function mem(bytes: number | null | undefined): string {
	if (bytes === null || bytes === undefined || bytes < 0) return 'unknown';
	const mib = bytes / 1048576;
	return mib >= 1024 ? `${(mib / 1024).toFixed(1)} GiB` : mib >= 10 ? `${Math.round(mib)} MiB` : `${mib.toFixed(1)} MiB`;
}

export const cpu = (pct: number | null | undefined) => (pct === null || pct === undefined || pct < 0 ? 'unknown' : `${pct.toFixed(1)} %`);

/** The only shapes the server returns: sd-<project>-<service>-d<id>-a<try>. A name is never built for the shell otherwise. */
const NAME = /^[a-z0-9][a-z0-9_.-]{0,127}$/;
export const safeName = (n: string | undefined): n is string => !!n && NAME.test(n);

/** `docker exec` needs no quoting: the name matched the strict pattern above (and the server checked it too). */
export const execCommand = (name: string) => `docker exec -it ${name} sh`;

/** Quoted, so the shell never touches `^`. A project is a validated slug. */
export const psCommand = (project: string) => `docker ps --filter 'name=^sd-${project}-'`;

export const roleWord = (r: string) => (r === 'live' ? 'Live' : r === 'candidate' ? 'Candidate' : r === 'old' ? 'Old' : r);
