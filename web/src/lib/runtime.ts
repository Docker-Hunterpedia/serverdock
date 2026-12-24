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

/** The server's own container pattern (agentops containerName()): sd-<project>-<service>-d<deploy id>-a<try>[-i<further container>], at most 96
 *  characters. A name is put in a shell command only if it matches. */
const NAME = /^sd-[a-z][a-z0-9]*(?:-[a-z0-9]+)*-[a-z][a-z0-9]*(?:-[a-z0-9]+)*-d[0-9]{1,18}-a[0-9]{1,9}(?:-i[0-9]{1,3})?$/;
export const safeName = (n: string | undefined): n is string => !!n && n.length <= 96 && NAME.test(n);

/** A project name: a lowercase letter first, then letters, digits and single hyphens (30 at most). */
const SLUG = /^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/;
export const safeProject = (p: string | undefined): p is string => !!p && p.length <= 30 && SLUG.test(p);

/** `docker exec` needs no quoting: the name matched the strict pattern. Empty when it does not (show no command). */
export const execCommand = (name: string) => (safeName(name) ? `docker exec -it ${name} sh` : '');

/** Quoted, so the shell never touches `^`. Empty when the project is not a valid name (show no command). */
export const psCommand = (project: string) => (safeProject(project) ? `docker ps --filter 'name=^sd-${project}-'` : '');

export const roleWord = (r: string) => (r === 'live' ? 'Live' : r === 'candidate' ? 'Candidate' : r === 'old' ? 'Old' : r);
