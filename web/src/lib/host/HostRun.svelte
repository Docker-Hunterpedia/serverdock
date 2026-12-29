<script lang="ts" module>
	import type { Follow, Job } from './jobs';
	/** What one step came to: work on the server to follow, what it did in words, or nothing to add. */
	export type Went = { job: number } | { follow: Follow } | string | void;
	export type RunStep = { label: string; go: (code: string) => Promise<Went> };
	export type Run = {
		/** Names the action and the server, as a question. */
		title: string;
		happens: string;
		/** What stays as it is. */
		keeps?: string;
		/** More to read first. */
		lines?: string[];
		warnings?: string[];
		/** A command to keep before the change, with a copy button, and what it is for. */
		command?: { say: string; text: string };
		/** The button: it repeats the action. */
		confirm: string;
		danger?: boolean;
		/** recent: a code from the last minutes counts too. own: this one change takes a code of its own. */
		code?: 'recent' | 'own';
		/** A name to type exactly. */
		typed?: string;
		/** The title while it runs, "Making the swap file". */
		doing: string;
		steps: RunStep[];
		/** What is true afterwards. */
		done: string | ((j?: Job) => string);
		/** What a failure leaves, said after the server's own reason. */
		failed?: string;
		/** false: nothing to ask, it starts at once. */
		ask?: boolean;
		/** Steps do not depend on each other: the rest still runs when one fails. */
		apart?: boolean;
		/** The page follows the work itself: the dialog closes once the server took it. */
		hand?: (w: Went) => void;
		onend?: (ok: boolean) => void;
	};
</script>

<script lang="ts">
	// The one dialog of a change on the server (plan 0049 S6): the question with what happens and what does not, the code
	// where the change asks for one, and then what the server really says about the work until it ended. It can be closed
	// meanwhile: the work goes on, and the page is told when it ends.
	import { goto } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
	import Dialog from '../Dialog.svelte';
	import Field from '../Field.svelte';
	import OtpInput from '../OtpInput.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import CopyCommand from './CopyCommand.svelte';
	import { ApiError, reauth, runAction, signedOutReason } from '../api';
	import { closeOnLeave } from '../leave';
	import { mutationMessage } from '../services';
	import { followJob } from './jobs';

	type At = { label: string; state: 'waiting' | 'now' | 'done' | 'failed' | 'unknown'; text: string };
	const EVERY = 1500;
	const GIVE_UP = 10 * 60_000;

	let dialog: Dialog | undefined = $state();
	let spec: Run | undefined = $state();
	let phase: 'ask' | 'run' | 'done' | 'failed' | 'unknown' = $state('ask');
	let steps: At[] = $state([]);
	let result = $state('');
	let away = $state(false);
	let wantsCode = $state(false);
	let code = $state('');
	let typed = $state('');
	let codeError = $state('');
	let typedError = $state('');
	let error = $state('');
	let said = $state('');
	let sending = $state(false);
	let codeEl: HTMLInputElement | undefined = $state();
	let typedEl: HTMLInputElement | undefined = $state();
	let title: HTMLElement | undefined = $state();
	let turn = 0;
	let gone = false;
	const uid = $props.id();

	onDestroy(() => {
		gone = true;
		turn++;
	});
	closeOnLeave(() => dialog?.close());

	/** A code that was given a moment ago still counts, so it is not asked for again. */
	async function codeCounts(): Promise<boolean> {
		try {
			return Date.parse((await runAction<{ mfa_fresh_until: string }>('auth.session_info')).mfa_fresh_until) > Date.now() + 20_000;
		} catch {
			return false;
		}
	}
	export async function ask(r: Run) {
		const mine = ++turn;
		const need = r.code === 'own' || (r.code === 'recent' && !(await codeCounts()));
		if (gone || mine !== turn) return;
		spec = r;
		phase = 'ask';
		steps = r.steps.map((s) => ({ label: s.label, state: 'waiting', text: '' }));
		code = typed = codeError = typedError = error = said = result = '';
		wantsCode = need;
		away = sending = false;
		dialog?.open();
		if (r.ask === false) await start(mine, '');
	}
	export const close = () => dialog?.close();

	async function signedOut(e: ApiError) {
		dialog?.close();
		// Too many wrong codes end the session.
		await goto(`/signed-out?reason=${e.code === 'revoked' && wantsCode ? 'step_up' : signedOutReason(e.code)}`);
	}
	async function complain(where: 'code' | 'typed' | 'form', text: string) {
		if (where === 'code') codeError = text;
		else if (where === 'typed') typedError = text;
		else error = text;
		await tick();
		if (where === 'code') {
			codeEl?.focus();
			codeEl?.select();
		} else if (where === 'typed') typedEl?.focus();
	}
	/** Puts the refusal of a code at its field; false: it is about something else. */
	async function codeRefused(e: ApiError): Promise<boolean> {
		if (e.needsStepUp) {
			wantsCode = true;
			code = '';
			await complain('code', 'This change needs a new code.');
		} else if (e.code === 'invalid_code') {
			const n = e.failuresLeft;
			await complain('code', `That code is wrong.${n === undefined ? '' : ` ${n} ${n === 1 ? 'try' : 'tries'} left before you are signed out.`}`);
		} else if (e.code === 'code_reused') await complain('code', 'That code was already used. Wait for the next one.');
		else if (e.code === 'rate_limited' && wantsCode && e.retryAfter) await complain('code', `Too many tries. Try again in ${e.retryAfter} seconds.`);
		else return false;
		return true;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (sending || !spec) return;
		error = codeError = typedError = '';
		if (spec.typed && typed.trim() !== spec.typed) return complain('typed', `Type ${spec.typed} exactly as shown.`);
		if (wantsCode && !/^\d{6}$/.test(code)) return complain('code', 'Enter the 6 digits from your authenticator app.');
		await start(turn, code);
	}
	async function start(mine: number, c: string) {
		const r = spec!;
		sending = true;
		said = 'Asking the server…';
		let first: Went;
		try {
			if (wantsCode && r.code === 'recent') {
				await reauth(c);
				wantsCode = false; // it counts from here on, also when the change itself is refused
			}
			first = await r.steps[0].go(c);
		} catch (x) {
			if (mine !== turn) return;
			said = '';
			if (!(x instanceof ApiError)) throw x;
			if (x.status === 401) return void (await signedOut(x));
			if (!(await codeRefused(x))) await complain('form', mutationMessage(x));
			return;
		} finally {
			if (mine === turn) {
				sending = false;
				code = '';
			}
		}
		if (mine !== turn) return;
		if (r.hand) {
			dialog?.close();
			r.hand(first);
			return;
		}
		phase = 'run';
		said = '';
		await tick();
		title?.closest('dialog')?.querySelector<HTMLElement>('h2')?.focus();
		await work(mine, r, first);
	}

	async function work(mine: number, r: Run, first: Went) {
		let bad = 0;
		let unknown = 0;
		let last: Job | undefined;
		for (let i = 0; i < r.steps.length; i++) {
			const at = steps[i];
			at.state = 'now';
			try {
				const went = i === 0 ? first : await r.steps[i].go('');
				if (mine !== turn) return;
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
				if (mine !== turn) return;
				if (!(x instanceof ApiError)) throw x;
				if (x.status === 401) return void (await signedOut(x));
				at.state = x.code === 'network' ? 'unknown' : 'failed';
				at.text = mutationMessage(x);
			}
			if (at.state === 'failed') bad++;
			if (at.state === 'unknown') unknown++;
			if (at.state !== 'done' && !r.apart) break;
		}
		phase = bad ? 'failed' : unknown ? 'unknown' : 'done';
		const why = steps.find((s) => s.state === 'failed' || s.state === 'unknown')?.text ?? '';
		result = phase === 'done' ? (typeof r.done === 'string' ? r.done : r.done(last)) : [r.apart ? '' : why, r.failed].filter(Boolean).join(' ') || 'It did not finish.';
		r.onend?.(phase === 'done');
	}
	async function watch(mine: number, at: At, follow: Follow): Promise<Awaited<ReturnType<Follow>> | undefined> {
		let answered = Date.now();
		for (;;) {
			try {
				const seen = await follow();
				if (mine !== turn) return undefined;
				answered = Date.now();
				away = false;
				if (seen.state === 'queued') at.text = 'Waiting for the server to start it.';
				else if (seen.state === 'running') at.text = 'The server is working on it.';
				else return seen;
			} catch (x) {
				if (mine !== turn) return undefined;
				if (!(x instanceof ApiError)) throw x;
				if (x.status === 401) {
					await signedOut(x);
					return undefined;
				}
				away = true;
				if (Date.now() - answered > GIVE_UP) return { state: 'unknown', text: 'ServerDock has not answered for 10 minutes, so how it ended is not known.' };
			}
			await new Promise((res) => setTimeout(res, EVERY));
			if (mine !== turn) return undefined;
		}
	}
	const WORD = { waiting: 'Waiting', now: 'Now', done: 'Done', failed: 'Failed', unknown: 'Unknown' };
	function closed() {
		code = '';
		// Closed as a question: nothing was asked of the server. While it runs, the work is followed on.
		if (phase === 'ask' && !sending) turn++;
	}
</script>

<Dialog bind:this={dialog} title={spec ? (phase === 'ask' ? spec.title : spec.doing) : ''} onclose={closed} headingFirst={!wantsCode && !spec?.typed}>
	{#if spec}
		<div class="sr" role="status" bind:this={title}>{phase === 'ask' ? said : phase === 'run' ? (away ? 'ServerDock is not answering yet.' : 'Working.') : ''}</div>
		{#if phase === 'ask'}
			<form onsubmit={submit} novalidate>
				<p>{spec.happens}</p>
				{#each spec.lines ?? [] as l (l)}<p>{l}</p>{/each}
				{#each spec.warnings ?? [] as w (w)}<p class="warn"><StatusIcon name="warn" /> {w}</p>{/each}
				{#if spec.keeps}<p class="keeps">{spec.keeps}</p>{/if}
				{#if spec.command}<CopyCommand {...spec.command} />{/if}
				{#if spec.typed}<Field id="{uid}-name" label="Type {spec.typed} to confirm" bind:value={typed} bind:el={typedEl} error={typedError} />{/if}
				{#if wantsCode}
					<div class="otp-wrap"><OtpInput id="{uid}-code" label="6-digit code" bind:value={code} bind:el={codeEl} invalid={!!codeError} describedby="{uid}-code-msg" /></div>
					<p id="{uid}-code-msg" class={codeError ? 'error center' : 'hint center'}>{codeError || 'From your authenticator app.'}</p>
				{/if}
				<div role="alert">{#if error}<p class="error"><StatusIcon name="error" /> {error}</p>{/if}</div>
				<div class="actions">
					<button type="button" onclick={() => dialog?.close()}>Cancel</button>
					<button type="submit" class={spec.danger ? 'danger-confirm' : 'primary'} aria-disabled={sending ? 'true' : undefined}>{spec.confirm}</button>
				</div>
			</form>
		{:else}
			<ol role="list" data-testid="run-steps">
				{#each steps as s (s.label)}
					<li class={s.state}>
						<span class="mark" aria-hidden="true">{#if s.state === 'done'}<StatusIcon name="ok" />{:else if s.state === 'failed'}<StatusIcon name="error" />{:else if s.state === 'unknown'}◌{:else}<i></i>{/if}</span>
						<span class="what">{s.label}{#if s.text && (steps.length > 1 || s.state === 'now')}<span class="why">{s.text}</span>{/if}</span>
						<span class="state">{WORD[s.state]}</span>
					</li>
				{/each}
			</ol>
			{#if phase === 'run' && away}<p class="note" data-testid="run-away">ServerDock is not answering yet. That is normal while it restarts; this keeps trying.</p>{/if}
			<div role="status" data-testid="run-result">
				{#if phase !== 'run'}<p class="res"><StatusIcon name={phase === 'done' ? 'ok' : phase === 'failed' ? 'error' : 'info'} /> <span>{result}</span></p>{/if}
			</div>
			{#if phase === 'run'}<p class="note">You can close this: the work goes on.</p>{/if}
			<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
		{/if}
	{/if}
</Dialog>

<style>
	.keeps {
		color: var(--muted);
	}
	.otp-wrap {
		max-width: 22rem;
		margin: 0 auto;
	}
	.otp-wrap :global(.field) {
		margin: 0;
	}
	.center {
		margin: 0.5rem 0 0;
		text-align: center;
	}
	.actions {
		justify-content: flex-end;
		margin-top: 1rem;
	}
	ol {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
	}
	li {
		display: grid;
		grid-template-columns: 1.25rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		padding: 0.5rem 0.875rem;
		border-bottom: 1px solid var(--line);
	}
	li:last-child {
		border-bottom: 0;
	}
	.mark {
		display: grid;
		place-items: center;
	}
	i {
		width: 0.875rem;
		height: 0.875rem;
		border: 1.5px solid var(--field);
		border-radius: 50%;
	}
	.now i {
		border-color: var(--accent-mark);
		border-top-color: transparent;
	}
	@media (prefers-reduced-motion: no-preference) {
		.now i {
			animation: turn 0.9s linear infinite;
		}
	}
	@keyframes turn {
		to {
			transform: rotate(1turn);
		}
	}
	.waiting .what {
		color: var(--muted);
	}
	.now .what,
	.failed .what {
		font-weight: 600;
	}
	.why {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
		font-weight: 400;
	}
	.state {
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 1rem;
		font-weight: 600;
	}
</style>
