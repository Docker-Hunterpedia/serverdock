// What the pages of one server share: its row, whether its buttons are on, and its own figures. The layout reads them;
// a page that changed something asks for them again.
import { ApiError } from '../api';
import { hostStatus, type HostStatus } from '../hostupdates';
import { getHost, type SystemHost } from '../overview';
import type { ServerDetail } from '../servers';
import { jobsStatus, type JobsStatus } from './jobs';

export const srv = $state({
	name: '',
	s: undefined as ServerDetail | undefined,
	/** The page says on its own that the server is not there (or was removed): no head and no tabs. */
	gone: false,
	host: undefined as SystemHost | undefined,
	/** When `host` was read, by this browser's clock. */
	hostAt: 0,
	jobs: undefined as JobsStatus | undefined,
	jobsError: '',
	updates: undefined as HostStatus | undefined
});

export function forget(name: string) {
	Object.assign(srv, { name, s: undefined, gone: false, host: undefined, hostAt: 0, jobs: undefined, jobsError: '', updates: undefined });
}

/**
 * A change can end after its page, or all pages of the server, were left: what a page would only read for itself is then
 * not read.
 */
export const onServerPages = () => /^\/servers\/local(\/|$)/.test(location.pathname);

/** Reads what only this server has. Each figure that cannot be read is simply not shown. */
export async function readOwn(signal?: AbortSignal) {
	const soft = <T,>(p: Promise<T>) => p.catch(() => undefined);
	await Promise.all([
		soft(getHost(signal)).then((h) => {
			if (h && !signal?.aborted) Object.assign(srv, { host: h, hostAt: Date.now() });
		}),
		readJobs(signal),
		soft(hostStatus(signal)).then((u) => {
			if (u && !signal?.aborted) srv.updates = u;
		})
	]);
}
export async function readJobs(signal?: AbortSignal) {
	try {
		const j = await jobsStatus(signal);
		if (signal?.aborted) return;
		srv.jobs = j;
		srv.jobsError = '';
	} catch (e) {
		if (signal?.aborted) return;
		srv.jobsError = e instanceof ApiError ? e.message : 'Could not read this.';
	}
}

/** "14:32 CET": the server's clock, moved on from when it was read. */
export function serverClock(now: number): string {
	const h = srv.host;
	if (!h?.time_zone) return '';
	try {
		return new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', timeZone: h.time_zone, timeZoneName: 'short' }).format(new Date(Date.parse(h.sampled_at) + (now - srv.hostAt)));
	} catch {
		return ''; // a zone this browser does not know
	}
}
export const upText = (s: number | null | undefined) => {
	if (typeof s !== 'number') return '';
	const d = Math.floor(s / 86400);
	if (d >= 1) return `up ${d} ${d === 1 ? 'day' : 'days'}`;
	const h = Math.floor(s / 3600);
	return h >= 1 ? `up ${h} h` : `up ${Math.max(1, Math.floor(s / 60))} min`;
};
