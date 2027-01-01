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
		/** The server it changes; left out: the one ServerDock runs on. */
		server?: string;
		/** The page follows the work itself: the dialog closes once the server took it. */
		hand?: (w: Went) => void;
		onend?: (ok: boolean) => void;
	};
</script>

<script lang="ts">
	// The one dialog of a change on the server (plan 0049 S6): the question with what happens and what does not, the code
	// where the change asks for one, and then what the server really says about the work until it ended. It can be closed
	// meanwhile: the work goes on (run.svelte.ts follows it, not this component), and the page is told when it ends.
	import { onDestroy, tick } from 'svelte';
	import Dialog from '../Dialog.svelte';
	import Field from '../Field.svelte';
	import OtpInput from '../OtpInput.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import CopyCommand from './CopyCommand.svelte';
	import { ApiError, reauth, runAction } from '../api';
	import { closeOnLeave } from '../leave';
	import { mutationMessage } from '../services';
	import { busyWith, claim, dropped, howItEnded, isLost, release, runs, say, signedOut, work, type Live } from './run.svelte';

	let dialog: Dialog | undefined = $state();
	let spec: Run | undefined = $state();
	/** ask: the question. live: the run, this one's or the one that is still going. */
	let mode: 'ask' | 'live' = $state('ask');
	/** The run this dialog shows, while it is open. */
	let shown: Live | undefined = $state();
	let refused = $state('');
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
	let open = false;
	const uid = $props.id();

	const phase = $derived(mode === 'ask' ? 'ask' : (shown?.phase ?? 'run'));

	function unwatch() {
		if (shown) shown.watched--;
		shown = undefined;
	}
	function show(l: Live) {
		unwatch();
		mode = 'live';
		shown = l;
		shown.watched++;
	}
	onDestroy(() => {
		// The page took this away while the end was on screen, as the terminal's switch goes when it changed: the end is
		// said on the page instead, and the focus is not left on nothing.
		// Looked at a moment later: while the page is being changed, the run still reads as it was before that change.
		const l = open ? shown : undefined;
		if (l) {
			setTimeout(() => {
				if (l.phase === 'run' || dropped(l)) return;
				say(l.spec, l.phase === 'done', l.result, l.phase === 'unknown');
				// The dialog went with its switch, and the focus with the dialog: the heading takes it, not the body.
				if (document.activeElement === document.body) document.querySelector<HTMLElement>('#main h1')?.focus();
			});
		}
		gone = true;
		if (!sending) turn++;
		unwatch();
	});
	closeOnLeave(() => {
		open = false; // left by the person: what was on screen is not said again
		dialog?.close();
	});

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
		const need = !busyWith() && (r.code === 'own' || (r.code === 'recent' && !(await codeCounts())));
		if (gone || mine !== turn) return;
		unwatch();
		spec = r;
		mode = 'ask';
		code = typed = codeError = typedError = error = said = refused = '';
		wantsCode = need;
		sending = false;
		open = true;
		// One at a time: the one that is going is shown, with why the new one did not start.
		if (busyWith()) {
			refused = `Not started: “${busyWith()}” is still running. Try again when it has ended.`;
			show(runs.live!);
			dialog?.open();
			return;
		}
		dialog?.open();
		if (r.ask === false) await start(mine, '');
	}
	export const close = () => dialog?.close();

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
	/** The first step's error is not a plain refusal of the whole change. A refused code is, and stays in the question. */
	const ranPartly = (r: Run, x: unknown) =>
		x instanceof ApiError && !x.needsStepUp && !['invalid_code', 'code_reused', 'rate_limited'].includes(x.code) && (!!r.apart || ['stopped', 'skipped', 'unknown'].includes(x.code) || x.status >= 500);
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
		await tick(); // the same refusal again is announced again
		if (spec.typed && typed.trim() !== spec.typed) return complain('typed', `Type ${spec.typed} exactly as shown.`);
		if (wantsCode && !/^\d{6}$/.test(code)) return complain('code', 'Enter the 6 digits from your authenticator app.');
		await start(turn, code);
	}
	async function start(mine: number, c: string) {
		const r = spec!;
		if (busyWith()) return complain('form', `Not started: “${busyWith()}” is still running. Try again when it has ended.`);
		sending = true;
		said = 'Asking the server…';
		const l = claim(r);
		let first: Went;
		let asked = false;
		let failed: unknown;
		try {
			if (wantsCode && r.code === 'recent') {
				await reauth(c);
				wantsCode = false; // it counts from here on, also when the change itself is refused
			}
			if (dropped(l)) return;
			asked = true;
			first = await r.steps[0].go(c);
		} catch (x) {
			if (x instanceof ApiError && x.status === 401) {
				dialog?.close();
				return void (l.left || (await signedOut(x, wantsCode)));
			}
			if (dropped(l)) return;
			// Asked, and no answer: it may run, and is looked up below. An error that says part was done, or one of steps that
			// do not depend on each other, ends this step only. Neither is said to be not started.
			if (asked && (isLost(x) || ranPartly(r, x))) failed = x;
			else {
				release(l);
				if (!(x instanceof ApiError)) throw x;
				const refusal = mutationMessage(x);
				if (mine !== turn) {
					// Closed and asked again meanwhile: a dialog that shows this one closes, and the refusal is said on the page.
					if (shown === l) dialog?.close();
					say(r, false, `not started. ${refusal}`);
					return;
				}
				said = '';
				// Closed while the server was asked: the refusal is said on the page.
				if (!open || gone) say(r, false, `not started. ${refusal}`);
				if (!(await codeRefused(x))) await complain('form', refusal);
				return;
			}
		} finally {
			if (mine === turn) {
				sending = false;
				code = '';
			}
		}
		if (dropped(l)) return;
		if (r.hand && failed === undefined) {
			release(l);
			if (mine === turn || shown === l) dialog?.close();
			r.hand(first!);
			return;
		}
		if (mine === turn && open && !gone) {
			show(l);
			said = '';
			await tick();
			title?.closest('dialog')?.querySelector<HTMLElement>('h2')?.focus();
		}
		await work(l, first!, failed);
	}

	const WORD = { waiting: 'Waiting', now: 'Now', done: 'Done', failed: 'Failed', unknown: 'Unknown' };
	function closed() {
		code = '';
		open = false;
		// Closed as a question: nothing was asked of the server.
		if (mode === 'ask' && !sending) turn++;
		unwatch();
	}
</script>

<Dialog bind:this={dialog} title={spec ? (mode === 'ask' ? spec.title : (shown?.spec.doing ?? '')) : ''} onclose={closed} headingFirst={!wantsCode && !spec?.typed}>
	{#if spec}
		<div class="sr" role="status" bind:this={title}>{phase === 'ask' ? said : phase === 'run' ? (shown?.away ? 'ServerDock is not answering yet.' : 'Working.') : ''}</div>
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
				<!-- Always there, so that a refusal of a field is heard also when the focus is in it already. -->
				<div role="alert">{#if error}<p class="error"><StatusIcon name="error" /> {error}</p>{:else if codeError || typedError}<p class="sr">{codeError || typedError}</p>{/if}</div>
				<div class="actions">
					<button type="button" onclick={() => dialog?.close()}>Cancel</button>
					<button type="submit" class={spec.danger ? 'danger-confirm' : 'primary'} aria-disabled={sending ? 'true' : undefined}>{spec.confirm}</button>
				</div>
			</form>
		{:else if shown}
			<div role="alert">{#if refused}<p class="warn"><StatusIcon name="warn" /> {refused}</p>{/if}</div>
			<ol role="list" data-testid="run-steps">
				{#each shown.steps as s (s.label)}
					<li class={s.state}>
						<span class="mark" aria-hidden="true">{#if s.state === 'done'}<StatusIcon name="ok" />{:else if s.state === 'failed'}<StatusIcon name="error" />{:else if s.state === 'unknown'}◌{:else}<i></i>{/if}</span>
						<span class="what">{s.label}{#if s.text && (shown.steps.length > 1 || s.state === 'now')}<span class="why">{s.text}</span>{/if}</span>
						<span class="state">{WORD[s.state]}</span>
					</li>
				{/each}
			</ol>
			{#if phase === 'run' && shown.away}<p class="note" data-testid="run-away">ServerDock is not answering yet. That is normal while it restarts; this keeps trying.</p>{/if}
			<div role="status" data-testid="run-result">
				{#if phase !== 'run'}<p class="res"><StatusIcon name={phase === 'done' ? 'ok' : phase === 'failed' ? 'error' : 'info'} /> <span>{#if !shown.result.startsWith(howItEnded(phase === 'done', phase === 'unknown'))}<span class="sr">{howItEnded(phase === 'done', phase === 'unknown')} </span>{/if}{shown.result}</span></p>{/if}
			</div>
			{#if phase === 'run'}<p class="note">You can close this: the work goes on.{shown.steps.length > 1 ? ' Reloading or closing the browser stops the steps that are still waiting.' : ''}</p>{/if}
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
