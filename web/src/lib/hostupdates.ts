// Server (Linux) updates from the panel (plan 0030, ADR 0028): the action calls and the small decisions of the card.
// Every string from the server is shown as text. The three request actions need a fresh two-factor code.
import { runAction, withStepUp } from './api';
import type { components } from './api-types';
import { DAY_MS } from './time';

type S = components['schemas'];
export type HostStatus = S['HostUpdatesStatusOutput'];
export type HostPackages = S['HostUpdatesPackagesOutput'];
export type HostLog = S['HostUpdatesLogOutput'];

export const hostStatus = (signal?: AbortSignal) => runAction<HostStatus>('host.updates_status', {}, signal);
export const hostPackages = () => runAction<HostPackages>('host.updates_packages', {});
export const hostLog = (signal?: AbortSignal) => runAction<HostLog>('host.updates_log', {}, signal);
export const hostCheck = () => withStepUp(() => runAction<{ job: number }>('host.updates_check', {}));
/** The typed server name is the confirmation the server compares. */
/** The install carries the list that was shown (its hash): the server refuses when the last check no longer has it. */
export const hostUpgrade = (host: string, listSha256: string) => withStepUp(() => runAction<{ job: number }>('host.updates_upgrade', { list_sha256: listSha256 }, undefined, host));
export const hostReboot = (host: string) => withStepUp(() => runAction<{ job: number }>('host.reboot', {}, undefined, host));

/** A run is under way: root is working, or the server is going down. */
export const runLive = (s: HostStatus | undefined) => s?.run?.state === 'running' || (s?.run?.state === 'rebooting' && !s.run.interrupted);
/** The last check is under 24 hours old. */
export const fresh = (s: HostStatus, now = Date.now()) => s.checked && !!s.last_check_at && now - new Date(s.last_check_at).getTime() < DAY_MS;
/** Install is offered after a check from the last 24 hours that found something. */
export const installable = (s: HostStatus, now = Date.now()) => fresh(s, now) && s.pending > 0 && !!s.list_sha256 && !!s.hostname;
/** The job is still going (queued or running). */
export const jobLive = (j: HostStatus['job']) => !!j && (j.state === 'queued' || j.state === 'running');
export const needsRestart = (s: HostStatus) => s.restart_needed === 'on' || s.run?.restart_needed === 'on';
export const autoWord = (v: string) => (v === 'on' ? 'On' : v === 'off' ? 'Off' : 'Not known');
