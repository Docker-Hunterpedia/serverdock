// Stop and Start of a service (plan 0052): which of them a service offers, what the menu entries are and what the
// question before a Stop says. PowerDialog.svelte asks it and runs the action. Free of the app's imports, so node
// can test it (scripts/power.test.mjs).
import type { MenuEntry } from './MenuButton.svelte';

export type PowerService = {
	service: string;
	state: string;
	active_deploy?: number | null;
	database?: boolean;
	move_left?: string;
	environment?: string;
	environment_of?: string;
	stop?: { at?: string; by_admin?: boolean; reason?: string; waiting_for?: string } | null;
	domains?: { name: string; unicode?: string }[] | null;
	public_port?: number | null;
};

/** Said to a member where an administrator's Stop is in the way of a Start. */
export const ADMIN_STOPPED = 'An administrator stopped this service; ask one to start it.';

/** Whether the service is wanted stopped: a deploy by a person also starts it. */
export const wantedStopped = (s: Pick<PowerService, 'stop'> | undefined) => !!s?.stop?.at;

/** What a confirmation of a deploy adds for a stopped service. After a Stop that failed the app still runs, so
 *  nothing is added. */
export const alsoStarts = (s: (Pick<PowerService, 'stop'> & { state?: string }) | undefined) => (wantedStopped(s) && s?.state !== 'stop_failed' ? ['It is stopped: this also starts it.'] : []);

type Counted = { state: string; stop?: { waiting_for?: string; progress?: { elapsed_s: number; longest_s: number; over: boolean } | null } | null };

/** The words of the banner while a service stops (plan 0069, D9). stale: the page asks no more, so a number would be old. */
export function stoppingText(s: Counted, stale: boolean, waiting: (job: string) => string): string {
	if (s.stop?.waiting_for) return `Stopping: waiting for ${waiting(s.stop.waiting_for)} to end. The app still runs.`;
	const p = s.stop?.progress;
	if (stale) return 'Stopping. Use Refresh to see how it goes.';
	if (!p) return 'Stopping. The app may still run.';
	return p.over ? `Stopping. The ${p.longest_s} s are over; waiting for Docker to end it.` : `Stopping, ${p.elapsed_s} of ${p.longest_s} s`;
}

/** What the status line says about a stop, at most once each (D10): at the start and when the time is over. The count itself is never spoken. */
export function stopNews(ref: string, s: Counted | undefined, told: { start: boolean; over: boolean }): string {
	if (s?.state !== 'stopping') {
		told.start = told.over = false;
		return '';
	}
	const p = s.stop?.progress;
	// A wait under 10 s is over before it could be read out: only the end is said.
	if (!p || p.longest_s < 10) return '';
	if (p.over) {
		if (told.over) return '';
		told.over = told.start = true;
		return `The ${p.longest_s} seconds are over. Waiting for Docker to end ${ref}.`;
	}
	if (told.start) return '';
	told.start = true;
	return `Stopping ${ref}. This can take up to ${p.longest_s} seconds.`;
}

/** A reason as the server gave it, without its full stop: the sentence that quotes it has its own. */
export const bare = (reason: string | undefined) => (reason ?? '').replace(/[.\s]+$/, '');

/** How a followed Stop or Start ended, only from the state the server says: undefined while it goes on. `word` is
 *  the state's word, for a state that is neither outcome. */
export function powerEnd(s: PowerService, word: string): { text: string; failed: boolean } | undefined {
	if (s.state === 'stopping' || s.state === 'starting') return;
	const why = s.stop?.reason ? `: ${bare(s.stop.reason)}` : '';
	if (s.state === 'stopped') return { text: `${s.service} is stopped.`, failed: false };
	if (s.state === 'stop_failed') return { text: `${s.service} failed to stop${why}. Press Retry stop.`, failed: true };
	if (s.state === 'start_failed') return { text: `${s.service} failed to start${why}.`, failed: true };
	if (s.state === 'running' || s.state === 'published') return { text: `${s.service} is running.`, failed: false };
	if (s.state === 'unknown') return { text: `Status unknown: could not see how the containers of ${s.service} are.`, failed: false };
	return { text: `${s.service}: ${word}.`, failed: true };
}

/** A preview, a moved app and a service that was never deployed offer neither. */
const offers = (s: PowerService) => !!s.active_deploy && s.state !== 'moved' && !s.move_left && !/^pr-\d+$/.test(s.environment ?? '');

export const canStop = (s: PowerService, admin: boolean) => offers(s) && (!wantedStopped(s) || s.state === 'stop_failed') && (admin || !s.database);

// Not while it stops: Start is offered again once the server says how the Stop ended.
export const canStart = (s: PowerService, admin: boolean) => offers(s) && !!s.stop && s.state !== 'stopping' && (admin || !s.database);

export const stopWord = (s: Pick<PowerService, 'state'>) => (s.state === 'stop_failed' ? 'Retry stop' : 'Stop');

/** The entries of a service's menu: Stop, or Start, or both after a Stop that failed. */
export function powerEntries(s: PowerService, admin: boolean, act: { stop: (s: PowerService) => void; start: (s: PowerService) => void }): MenuEntry[] {
	const out: MenuEntry[] = [];
	if (canStart(s, admin)) {
		const refused = !admin && !!s.stop?.by_admin;
		// `why` keeps a refused entry reachable by keyboard, with its reason under it.
		out.push({ label: 'Start', disabled: refused, why: refused ? ADMIN_STOPPED : undefined, onpick: () => act.start(s) });
	}
	if (canStop(s, admin)) out.push({ label: stopWord(s), danger: true, onpick: () => act.stop(s) });
	return out;
}

/** The lines of the question before a Stop. `users` are the services that use this one, undefined when not known. */
export function stopLines(s: PowerService, users: string[] | undefined): string[] {
	const lines = [`${s.service} stops answering until you start it again. Its containers are stopped, not removed, and nothing is deleted.`];
	const domains = (s.domains ?? []).map((d) => d.unicode || d.name);
	if (domains.length) lines.push(`These addresses will answer “This service is stopped” (503): ${domains.join(', ')}.`);
	if (s.public_port) lines.push(s.database ? `Nothing can connect on port ${s.public_port}.` : `Port ${s.public_port} stays reserved and answers “This service is stopped” (503).`);
	if (s.database) lines.push('Nothing can connect to it, and its scheduled backups are skipped.');
	if (users === undefined) lines.push('Which services use it could not be read. Those that do may fail.');
	else if (users.length) lines.push(`These services use it and may fail: ${users.join(', ')}.`);
	lines.push('Webhooks, automatic updates and scheduled jobs will not start it.');
	return lines;
}
