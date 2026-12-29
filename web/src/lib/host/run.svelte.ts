// The one change on the server that is running (plan 0049). It is followed here, above every page: closing the dialog or
// opening another tab neither loses how it ended nor stops the steps that are still to come. Only reloading or closing
// the browser does. One runs at a time.
import { goto } from '$app/navigation';
import { ApiError, signedOutReason } from '../api';
import { mutationMessage } from '../services';
import { followJob, type Follow, type Job } from './jobs';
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
};

export const runs = $state({
	live: undefined as Live | undefined,
	/** How a run ended that no open dialog showed. */
	ended: undefined as { ok: boolean; unknown?: boolean; text: string } | undefined
});

const EVERY = 1500;
const GIVE_UP = 10 * 60_000;

export const busyWith = () => (runs.live?.phase === 'run' ? runs.live.spec.doing : '');

/** Takes the one place, before the server is asked. */
export function claim(spec: Run): Live {
	runs.ended = undefined;
	runs.live = { spec, phase: 'run', steps: spec.steps.map((s) => ({ label: s.label, state: 'waiting', text: '' })), result: '', away: false, watched: 0 };
	return runs.live;
}
/** Nothing is being followed: the server refused, or follows it on a page of its own. */
export function release(mine: Live) {
	if (runs.live === mine) runs.live = undefined;
}

/** The session ended: nothing more is asked. A person who already left by the sign-out keeps that page's words. */
export async function signedOut(e: ApiError, stepUp: boolean) {
	runs.live = runs.ended = undefined;
	if (location.pathname === '/signed-out' || location.pathname === '/login') return;
	// Too many wrong codes end the session.
	await goto(`/signed-out?reason=${e.code === 'revoked' && stepUp ? 'step_up' : signedOutReason(e.code)}`);
}

/** Runs the steps to their end, after the server took the first one. */
export async function work(mine: Live, first: Went) {
	const r = mine.spec;
	const gone = () => runs.live !== mine;
	let bad = 0;
	let unknown = 0;
	let last: Job | undefined;
	for (let i = 0; i < r.steps.length; i++) {
		const at = mine.steps[i];
		at.state = 'now';
		try {
			const went = i === 0 ? first : await r.steps[i].go('');
			if (gone()) return;
			if (typeof went === 'string') at.text = went;
			const follow = went && typeof went === 'object' ? ('follow' in went ? went.follow : followJob(went.job)) : undefined;
			if (follow) {
				const end = await watch(mine, at, follow);
				if (!end) return;
				last = end.job;
				at.state = end.state === 'done' ? 'done' : end.state === 'failed' ? 'failed' : 'unknown';
				at.text = end.text ?? '';
			} else at.state = 'done';
		} catch (x) {
			if (gone()) return;
			if (!(x instanceof ApiError)) throw x;
			if (x.status === 401) return void (await signedOut(x, false));
			at.state = x.code === 'network' ? 'unknown' : 'failed';
			at.text = mutationMessage(x);
		}
		if (at.state === 'failed') bad++;
		if (at.state === 'unknown') unknown++;
		if (at.state !== 'done' && !r.apart) break;
	}
	mine.phase = bad ? 'failed' : unknown ? 'unknown' : 'done';
	const why = mine.steps.find((s) => s.state === 'failed' || s.state === 'unknown')?.text ?? '';
	mine.result = mine.phase === 'done' ? (typeof r.done === 'string' ? r.done : r.done(last)) : [r.apart ? '' : why, r.failed].filter(Boolean).join(' ') || 'It did not finish.';
	if (!mine.watched) runs.ended = { ok: mine.phase === 'done', unknown: mine.phase === 'unknown', text: `${r.doing}: ${mine.result}` };
	r.onend?.(mine.phase === 'done');
}

async function watch(mine: Live, at: At, follow: Follow): Promise<Awaited<ReturnType<Follow>> | undefined> {
	const gone = () => runs.live !== mine;
	let answered = Date.now();
	for (;;) {
		try {
			const seen = await follow();
			if (gone()) return undefined;
			answered = Date.now();
			mine.away = false;
			if (seen.state === 'queued') at.text = 'Waiting for the server to start it.';
			else if (seen.state === 'running') at.text = 'The server is working on it.';
			else return seen;
		} catch (x) {
			if (gone()) return undefined;
			if (!(x instanceof ApiError)) throw x;
			if (x.status === 401) {
				await signedOut(x, false);
				return undefined;
			}
			mine.away = true;
			if (Date.now() - answered > GIVE_UP) return { state: 'unknown', text: 'ServerDock has not answered for 10 minutes, so how it ended is not known.' };
		}
		await new Promise((res) => setTimeout(res, EVERY));
		if (gone()) return undefined;
	}
}
