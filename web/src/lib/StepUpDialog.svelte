<script lang="ts">
	// Step-up: a sensitive action needs a fresh two-factor code (403 mfa_required).
	// The dialog asks for one, sends it to /auth/reauth, and resolves true when it was
	// accepted. Five wrong codes end the session (Signed-out, reason step_up).
	import { goto } from '$app/navigation';
	import { ApiError, NETWORK_MESSAGE, reauth, signedOutReason } from './api';
	import { Countdown, humanDuration } from './countdown.svelte';
	import { closeOnLeave } from './leave';
	import { currentOpener, trackOpener } from './opener';
	import { onMount, tick } from 'svelte';
	import Field from './Field.svelte';
	import type { Snippet } from 'svelte';

	// `title` and `children` are for a code that confirms one thing with facts to read first (plan 0045: an approval);
	// they are inside the dialog's description, and a dialog taller than the screen opens at its heading.
	let { title = 'Confirm it is you', children }: { title?: string; children?: Snippet } = $props();
	const uid = $props.id();

	let dialog: HTMLDialogElement | undefined = $state();
	let code = $state('');
	let error = $state('');
	let busy = $state(false);
	let status = $state('');
	let reason = $state('');
	let verb = $state('Confirm');
	// Countdown steps go only to the status region (never into `error`); the red error
	// goes away when the wait ends.
	const countdown = new Countdown((m) => {
		status = m;
		if (m === 'You can try again now.') error = '';
	});
	/** Announces through the status region even when the same text was announced before. */
	async function say(m: string) {
		status = '';
		await tick();
		status = m;
	}
	let field: HTMLInputElement | undefined = $state();
	let heading: HTMLHeadingElement | undefined = $state();
	let opener: HTMLElement | null = null;
	onMount(trackOpener);
	closeOnLeave(() => finish(false));
	let resolve: ((ok: boolean) => void) | undefined;

	/** `why` names what the code is for, e.g. "to delete shop/api"; `action` names the confirm button after what it does (default "Confirm"). */
	export function ask(why = '', action = 'Confirm'): Promise<boolean> {
		reason = why;
		verb = action;
		code = '';
		error = '';
		status = '';
		opener = currentOpener();
		dialog?.showModal();
		if (children && dialog && dialog.scrollHeight > dialog.clientHeight) {
			heading?.focus();
			dialog.scrollTop = 0;
		} else field?.focus();
		return new Promise((r) => (resolve = r));
	}
	/** Closes the dialog as if Cancel was chosen (the page navigated away). */
	export function close() {
		finish(false);
	}
	function finish(ok: boolean) {
		code = ''; // a used or abandoned code is never kept
		const r = resolve;
		resolve = undefined;
		if (dialog?.open) dialog.close();
		if (!r) return; // already finished (close() also fires the close event)
		r(ok);
		const back = opener;
		if (back?.isConnected) {
			back.focus(); // callers may move focus again afterwards
		}
	}
	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (countdown.active) {
			void say(`Try again in ${humanDuration(countdown.remaining)}.`);
			return;
		}
		if (busy) return;
		const c = code.replace(/\s/g, '');
		if (!/^\d{6}$/.test(c)) {
			error = 'Enter the 6 digits from your app.';
			field?.focus();
			void say(error);
			return;
		}
		busy = true;
		error = '';
		try {
			await reauth(c);
			finish(true);
		} catch (err) {
			// The typed code stays (a slip of one digit is corrected, not retyped); the field is selected so typing replaces it.
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				code = '';
				finish(false);
				// Too many wrong step-up codes end the session; any other 401 is the usual reason.
				await goto(`/signed-out?reason=${err.code === 'revoked' ? 'step_up' : signedOutReason(err.code)}`);
				return;
			}
			if (err.code === 'rate_limited') {
				countdown.start(err.retryAfter ?? 60);
				field?.focus();
				field?.select();
				return;
			}
			if (err.code === 'invalid_code') error = `That code is wrong.${err.failuresLeft !== undefined ? ` ${err.failuresLeft} ${err.failuresLeft === 1 ? 'try' : 'tries'} left before you are signed out.` : ''}`;
			else if (err.code === 'code_reused') error = 'That code was already used. Wait for the next one.';
			else if (err.code === 'network') error = NETWORK_MESSAGE;
			else error = err.message;
			field?.focus();
			field?.select();
			// Focus is already on the field, so also say the error where it is announced.
			if (error) void say(error);
		} finally {
			busy = false;
		}
	}
</script>

<!-- The close event comes later than close(): one that arrives after the dialog was opened again is not about it. -->
<dialog bind:this={dialog} aria-labelledby="{uid}-title" aria-describedby="{uid}-body" oncancel={(e) => { e.preventDefault(); finish(false); }} onclose={() => !dialog?.open && finish(false)}>
	<form onsubmit={submit} aria-busy={busy} novalidate>
		<h2 id="{uid}-title" bind:this={heading} tabindex="-1">{title}</h2>
		<div id="{uid}-body">
			{@render children?.()}
			<p>This change needs a fresh code from your authenticator app{reason ? `, ${reason}` : ''}.</p>
		</div>
		{#if countdown.active}<p class="banner">Try again in {countdown.text}</p>{/if}
		<div role="status" class="sr">{status}</div>
		<!-- One announcement path: the error is the field's own (aria-describedby, aria-invalid) and focus returns to the field, so it is read once. -->
		<Field id={children ? `${uid}-code` : 'stepup-code'} label="Code from your authenticator" bind:value={code} bind:el={field} inputmode="numeric" autocomplete="one-time-code" maxlength={7} {error} />
		<div class="actions">
			<button type="button" onclick={() => finish(false)}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy || countdown.active}>{verb}</button>
		</div>
	</form>
</dialog>

<style>
	dialog {
		/* In vw on a narrow screen: with large text, rem margins would leave no room for a word on a button. */
		max-width: min(28rem, calc(100vw - min(2rem, 5vw)));
		padding: min(1.5rem, 5vw);
		color: var(--text);
		background: var(--surface);
		border: 2px solid var(--field);
		border-radius: 0.75rem;
	}
	.actions button {
		padding-inline: min(1rem, 3vw);
	}
	dialog::backdrop {
		background: var(--qr-fg);
		opacity: 0.5;
	}
	h2 {
		margin-top: 0;
	}
</style>
