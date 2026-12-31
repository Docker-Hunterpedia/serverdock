// The one change on the server that is running (plan 0049). It is followed here, above every page: closing the dialog or
// opening another tab neither loses how it ended nor stops the steps that are still to come. Only reloading or closing
// the browser does. One runs at a time, and it belongs to the session that asked for it: when that ends, it is forgotten.
import { goto } from '$app/navigation';
import { ApiError, hasSession, onSessionEnd, signedOutReason } from '../api';
import { hostStatus } from '../hostupdates';
import { mutationMessage } from '../services';
import { followJob, jobsStatus, type Follow, type Job } from './jobs';
import type { Run, Went } from './HostRun.svelte';

export type At = { label: string; state: 'waiting' | 'now' | 'done' | 'failed' | 'unknown'; text: string };
export type Live = {
	spec: Run;
	/** run also while the server is still being asked. */
	phase: 'run' | 'done' | 'failed' | 'unknown';
	steps: At[];
	result: string;
	away: boolean;
	/** Open dialogs that show it. With none, its end is said on the page instead. */
	watched: number;
	/** The person signed out by their own choice: nothing is to be done about a late answer. */
	left?: boolean;
};

export const runs = $state({
	live: undefined as Live | undefined,
	/** How a run ended that no open dialog showed, and the server it was about. */
	ended: undefined as { ok: boolean; unknown?: boolean; text: string; server: string } | undefined
});

// Every change of who is signed in ends here: what one session asked for is never carried on, or told, in another.
onSessionEnd((signedOutHere) => {
	readers.clear();
	if (runs.live) runs.live.left = signedOutHere;
	runs.live = runs.ended = undefined;
});

const EVERY = 1500;
const UNWATCHED = 5000;
const LIMIT = 15_000; // one look at the server
const GIVE_UP = 10 * 60_000;

const readers = new Set<() => void>();
/**
 * For a page that was opened while a change goes on: its `onend` belongs to an earlier page, so `read` is called when it
 * ends. Gives back how to stop that, for when the page is left.
 */
export function afterRunning(read: () => void): () => void {
	if (runs.live?.phase !== 'run') return () => {};
	readers.add(read);
	return () => void readers.delete(read);
}

export const busyWith = () => (runs.live?.phase === 'run' ? runs.live.spec.doing : '');
/** How it ended is said in words first: the icon is not read. */
export const howItEnded = (ok: boolean, unknown = false) => (unknown ? 'Not known how it ended.' : ok ? 'Done.' : 'Failed.');
export const say = (spec: Run, ok: boolean, what: string, unknown = false) => {
	const server = spec.server ?? 'local';
	const how = howItEnded(ok, unknown);
	runs.ended = { ok, unknown, server, text: `${how} ${server === 'local' ? 'This server' : server}: ${spec.doing}: ${what}` };
};
/** Forgotten, or replaced: nothing more is sent or said for it. */
export const dropped = (mine: Live) => runs.live !== mine;

/** Takes the one place, before the server is asked. */
export function claim(spec: Run): Live {
	runs.ended = undefined;
	runs.live = { spec, phase: 'run', steps: spec.steps.map((s) => ({ label: s.label, state: 'waiting', text: '' })), result: '', away: false, watched: 0 };
	return runs.live;
}
/** Nothing is being followed: the server refused, or follows it on a page of its own. */
export function release(mine: Live) {
	if (runs.live !== mine) return;
	runs.live = undefined;
	readers.clear();
}

/** The session ended: the sign-in is asked for again. A person who already left by the sign-out keeps that page's words. */
export async function signedOut(e: ApiError, stepUp: boolean) {
	// A late 401 of a session that is over: somebody is signed in again.
	if (hasSession()) return;
	if (location.pathname === '/signed-out' || location.pathname === '/login') return;
	// Too many wrong codes end the session.
	await goto(`/signed-out?reason=${e.code === 'revoked' && stepUp ? 'step_up' : signedOutReason(e.code)}`);
}

/** A request for a change that got no answer that can be read: it may have been carried out. */
export const isLost = (x: unknown) =>
	// A 5xx in somebody else's words, such as a proxy's timeout page, says nothing about what ServerDock did.
	!(x instanceof ApiError) || x.code === 'network' || x.status === 502 || x.status === 504 || (x.status >= 500 && x.code === 'error');

/** One request to look at the server, given up after its time limit also when it never answers. */
async function limited<T>(look: (signal: AbortSignal) => Promise<T>): Promise<T> {
	const c = new AbortController();
	let timer: ReturnType<typeof setTimeout> | undefined;
	try {
		return await Promise.race([
			look(c.signal),
			new Promise<never>((_, no) => {
				timer = setTimeout(() => {
					c.abort();
					no(new Error('no answer'));
				}, LIMIT);
			})
		]);
	} finally {
		clearTimeout(timer);
	}
}

/** Waits for the next look: longer while nobody watches. false: the run is gone. */
async function pause(mine: Live): Promise<boolean> {
	for (let waited = 0; waited < (mine.watched ? EVERY : UNWATCHED); waited += 500) {
		await new Promise((res) => setTimeout(res, 500));
		if (dropped(mine)) return false;
	}
	return true;
}

/** 4xx that another look will not change. */
const refused = (x: unknown): x is ApiError => x instanceof ApiError && x.status >= 400 && x.status < 500 && x.status !== 408 && x.status !== 429;

type Seen = Awaited<ReturnType<Follow>>;

/**
 * Looks until `look` has something to say. A look that fails is tried again, for 10 minutes; a refusal is not, and
 * comes back as it is. undefined: the run was forgotten, or the session ended.
 */
async function until<T>(mine: Live, look: (signal: AbortSignal) => Promise<T | undefined>): Promise<{ value: T } | { refusal: ApiError } | { silent: true } | undefined> {
	let answered = Date.now();
	for (;;) {
		try {
			const value = await limited(look);
			if (dropped(mine)) return undefined;
			answered = Date.now();
			mine.away = false;
			if (value !== undefined) return { value };
		} catch (x) {
			if (x instanceof ApiError && x.status === 401) {
				if (!mine.left) await signedOut(x, false);
				return undefined;
			}
			if (dropped(mine)) return undefined;
			if (refused(x)) return { refusal: x };
			mine.away = true;
			if (Date.now() - answered > GIVE_UP) return { silent: true };
		}
		if (!(await pause(mine))) return undefined;
	}
}

/** `stop`: no later step may start. */
async function watch(mine: Live, at: At, follow: Follow): Promise<(Seen & { stop?: boolean }) | undefined> {
	const out = await until(mine, async (signal) => {
		const seen = await follow(signal);
		if (seen.state === 'queued') at.text = 'Waiting for the server to start it.';
		else if (seen.state === 'running') at.text = 'The server is working on it.';
		else return seen;
		return undefined;
	});
	if (!out) return undefined;
	if ('value' in out) return out.value;
	if ('silent' in out) return { state: 'unknown', text: 'ServerDock has not answered for 10 minutes, so how it ended is not known.' };
	const x = out.refusal;
	const stop = x.status === 403;
	return { state: 'unknown', stop, text: `${mutationMessage(x)} ${stop ? 'This session may not see the job, so how it ended is not known here.' : 'How it ended is not known here.'}` };
}

/** After a lost answer: the server's jobs are read before anything is said about it. */
async function lookUp(mine: Live, at: At): Promise<{ text: string; stop: boolean } | undefined> {
	at.text = 'The answer was lost. Reading the server’s jobs.';
	const out = await until(mine, async (signal) => {
		const [jobs, updates] = await Promise.all([jobsStatus(signal), hostStatus(signal).catch(() => undefined)]);
		if ([jobs.job?.state, updates?.job?.state].some((s) => s === 'queued' || s === 'running')) return 'busy';
		return updates ? 'idle' : 'unread';
	});
	if (!out) return undefined;
	const seen = 'value' in out ? out.value : 'unread';
	// Not everything a change does is a job of the server, so "no job" does not say that it ended.
	const jobs =
		seen === 'busy' ? 'A job is running on the server now, and it may be this one: wait for it to end.' : seen === 'idle' ? 'No job is running on the server now, but this work may still be going on: it may not have started, may still be running, or may have ended.' : 'The server’s jobs cannot be read either.';
	const stop = 'refusal' in out && out.refusal.status === 403;
	return { stop, text: `ServerDock does not know whether it started, because the answer was lost. ${jobs} Look at the result on this page before you try again.` };
}

/** Runs the steps to their end. `failed`: what the first step threw, when its answer was lost. */
export async function work(mine: Live, first: Went, failed?: unknown) {
	const r = mine.spec;
	let bad = 0;
	let unknown = 0;
	let last: Job | undefined;
	try {
		for (let i = 0; i < r.steps.length; i++) {
			if (dropped(mine)) return;
			const at = mine.steps[i];
			at.state = 'now';
			let stop = false;
			try {
				if (i === 0 && failed !== undefined) throw failed;
				const went = i === 0 ? first : await r.steps[i].go('');
				if (dropped(mine)) return;
				if (typeof went === 'string') at.text = went;
				const follow = went && typeof went === 'object' ? ('follow' in went ? went.follow : followJob(went.job)) : undefined;
				if (follow) {
					const end = await watch(mine, at, follow);
					if (!end) return;
					last = end.job;
					stop = !!end.stop;
					at.state = end.state === 'done' ? 'done' : end.state === 'failed' ? 'failed' : 'unknown';
					at.text = end.text ?? '';
				} else at.state = 'done';
			} catch (x) {
				if (x instanceof ApiError && x.status === 401) {
					if (!mine.left) await signedOut(x, false);
					return;
				}
				if (dropped(mine)) return;
				if (isLost(x)) {
					const found = await lookUp(mine, at);
					if (!found) return;
					stop = found.stop;
					at.state = 'unknown';
					at.text = found.text;
				} else {
					const e = x as ApiError;
					stop = e.status === 403 && !e.needsStepUp;
					at.state = e.code === 'unknown' ? 'unknown' : 'failed';
					at.text = mutationMessage(e);
				}
			}
			if (at.state === 'failed') bad++;
			if (at.state === 'unknown') unknown++;
			if (at.state !== 'done' && (stop || !r.apart)) break;
		}
		mine.phase = bad ? 'failed' : unknown ? 'unknown' : 'done';
		const why = mine.steps.find((s) => s.state === 'failed' || s.state === 'unknown')?.text ?? '';
		if (mine.phase === 'done') mine.result = typeof r.done === 'string' ? r.done : r.done(last);
		// What a failure leaves is not said of an end that is not known.
		else if (mine.phase === 'unknown') mine.result = r.apart ? `How some of it ended is not known. ${why}` : why;
		else mine.result = [r.apart ? '' : why, r.failed].filter(Boolean).join(' ') || 'It did not finish.';
	} catch {
		// Words for the end that could not be made: the run still ends, as unknown, below.
		mine.phase = 'run';
	} finally {
		// Whatever happened, the one place is freed.
		if (mine.phase === 'run') {
			mine.phase = 'unknown';
			mine.result = 'How it ended is not known here. Look at the result on this page.';
		}
		if (!dropped(mine)) {
			if (!mine.watched) say(r, mine.phase === 'done', mine.result, mine.phase === 'unknown');
			r.onend?.(mine.phase === 'done');
			const waiting = [...readers];
			readers.clear();
			waiting.forEach((read) => read());
		}
	}
}
