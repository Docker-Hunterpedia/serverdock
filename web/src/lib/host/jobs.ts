// What the pages of the server ask it (plan 0049): the types, and how a job on the server is followed to its end. A job
// is said to be done only when the server recorded it; what was not seen is "unknown".
import { giveUpAfter, runAction } from '../api';
import type { components } from '../api-types';
import { bytes } from '../docker';
import { hostStatus } from '../hostupdates';

type S = components['schemas'];
export type JobsStatus = S['HostJobsStatusOutput'];
export type Job = NonNullable<JobsStatus['job']>;
export type HostService = S['HostServicesOutput']['services'][number];
export type HostSettings = S['HostServerSettingsOutput'];
export type HostKeys = S['HostSshKeysOutput'];
export type HostLogs = S['HostLogsOutput'];
export type HostCheck = S['HostCheckOutput'];
export type CheckLine = HostCheck['lines'][number];

export const jobsStatus = (signal?: AbortSignal) => runAction<JobsStatus>('host.jobs_status', {}, signal);
export const readServices = (signal?: AbortSignal) => runAction<S['HostServicesOutput']>('host.services', {}, signal);
export const readSettings = (signal?: AbortSignal) => runAction<HostSettings>('host.server_settings', {}, signal);
export const readKeys = (signal?: AbortSignal) => runAction<HostKeys>('host.ssh_keys', {}, signal);

export type Seen = { state: 'queued' | 'running' | 'done' | 'failed' | 'unknown'; text?: string; job?: Job };
/** One look at work that was asked for. It throws when the server did not answer. */
export type Follow = () => Promise<Seen>;

const NOT_SEEN = 'Another job started since, so how this one ended is not known here. Look at the result on this page.';

/** Follows a server job by its number. */
export const followJob =
	(id: number): Follow =>
	async () => {
		// A request that hangs would leave its window on "Working" for ever.
		const j = (await jobsStatus(giveUpAfter(10_000))).job;
		if (!j || j.id < id) return { state: 'queued' };
		if (j.id > id) return { state: 'unknown', text: NOT_SEEN };
		if (j.state === 'queued') return { state: 'queued' };
		if (j.state === 'running') return { state: 'running' };
		if (j.state === 'succeeded') return { state: 'done', job: j };
		return { state: 'failed', text: j.error || 'The server did not say why.', job: j };
	};

/** Follows turning the server buttons on: the next check for updates does it, and records how it went. */
export const followEnable =
	(id: number, asked = Date.now()): Follow =>
	async () => {
		const s = await jobsStatus();
		if (s.state === 'on') return { state: 'done' };
		// A minute of room for a browser whose clock is ahead.
		if (s.setup?.state === 'failed' && Date.parse(s.setup.at) > asked - 60_000) return { state: 'failed', text: s.setup.message };
		const j = (await hostStatus()).job;
		if (j && j.id >= id && j.state !== 'queued' && j.state !== 'running') return { state: 'failed', text: j.error || 'The check for updates ended, and the buttons are not on. Run sudo serverdock host-jobs enable on the server.' };
		return { state: j?.state === 'running' ? 'running' : 'queued' };
	};

/** Said where a page needs the server buttons and they are not on. */
export const JOBS_OFF: Record<string, string> = {
	not_set_up: 'The server buttons are not set up yet. They run a short, fixed list of jobs on the server, such as restarting a service or making a swap file.',
	off: 'The server buttons were turned off at the server, so only the server turns them on again.',
	unavailable: 'The server buttons are not available here. They need Debian or Ubuntu with systemd, and ServerDock installed with sudo.'
};

export const sizeOf = (n: number | null | undefined) => (typeof n === 'number' && n >= 0 ? bytes(n) : 'unknown');
export const DAYS: Record<string, string> = { daily: 'Every day', mon: 'Monday', tue: 'Tuesday', wed: 'Wednesday', thu: 'Thursday', fri: 'Friday', sat: 'Saturday', sun: 'Sunday' };
export const hourText = (h: number) => `${String(h).padStart(2, '0')}:00`;
