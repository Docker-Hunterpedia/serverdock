<script lang="ts">
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, SIGN_IN_UNREACHABLE, setupStatus, twoFactor, twoFactorPasskeyBegin, unknownOutcome } from '../../../../lib/api';
	import { getPasskey, PasskeyCancelled, passkeySupported } from '../../../../lib/passkey';
	import { Countdown, humanDuration } from '../../../../lib/countdown.svelte';
	import { flash, flow } from '../../../../lib/flow.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Field from '../../../../lib/Field.svelte';
	import OtpInput from '../../../../lib/OtpInput.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import type { IconName } from '../../../../lib/mark';

	let recoveryMode = $state(false);
	let code = $state('');
	let recoveryCode = $state('');
	let busy = $state(false);
	let expired = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let statusIcon: IconName | undefined = $state();
	let waiting = $state(false);
	let cancel: AbortController | undefined;
	let passkeyButton: HTMLButtonElement | undefined = $state();
	let cancelButton: HTMLButtonElement | undefined = $state();
	let fieldError: Record<string, string> = $state({});
	let alerts: Alerts | undefined = $state();
	const countdown = new Countdown((m) => (status = m));
	const locked = $derived(busy || countdown.active || expired);
	function refuse(): boolean {
		if (countdown.active) status = `Try again in ${humanDuration(countdown.remaining)}.`;
		return locked;
	}

	// The pending step lasts 5 minutes. About a minute before it ends a polite status
	// says so (focus never moves); at the end the page says to sign in again.
	let warnTimer: ReturnType<typeof setTimeout> | undefined;
	let endTimer: ReturnType<typeof setTimeout> | undefined;
	// A passkey can replace the code, on the panel domain only (plan 0013).
	let offerPasskey = $state(false);
	onMount(() => {
		// The code is what this page is for: put the caret in it, so typing (or the authenticator's autofill) works at once.
		document.getElementById('code')?.focus();
		if (passkeySupported())
			setupStatus()
				.then((st) => (offerPasskey = st.passkey_sign_in === true))
				.catch(() => {});
		if (flow.pendingUntil > 0) {
			const left = flow.pendingUntil - Date.now();
			if (left <= 0) return void expire();
			endTimer = setTimeout(expire, left);
			if (left > 60_000) warnTimer = setTimeout(() => minuteLeft(), left - 60_000);
			else minuteLeft();
		}
	});
	function minuteLeft() {
		status = 'About a minute left to enter your code.';
		statusIcon = 'warn';
	}
	onDestroy(() => {
		clearTimeout(warnTimer);
		clearTimeout(endTimer);
		countdown.stop();
		cancel?.abort();
	});
	async function expire() {
		expired = true;
		status = '';
		statusIcon = undefined;
		error = 'This step expired. Sign in again.';
		links = [];
		await tick();
		alerts?.focus(); // the form is gone, so focus must not be left on nothing
	}

	async function toggleMode() {
		recoveryMode = !recoveryMode;
		error = null;
		links = [];
		fieldError = {};
		await tick();
		document.getElementById(recoveryMode ? 'recovery' : 'code')?.focus();
		statusIcon = undefined;
		status = recoveryMode ? 'Enter one of your recovery codes instead.' : 'Enter the code from your authenticator app instead.';
	}

	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	/** Cancel while the browser's passkey sheet is open: abort() with no reason, so the browser rejects with an AbortError. */
	function cancelPasskey() {
		cancel?.abort();
	}

	async function usePasskey() {
		if (refuse()) return;
		error = null;
		links = [];
		fieldError = {};
		busy = true;
		waiting = true;
		status = 'Waiting for your passkey…';
		statusIcon = undefined;
		const ctrl = new AbortController();
		cancel = ctrl;
		await tick();
		cancelButton?.focus();
		try {
			const assertion = await getPasskey(await twoFactorPasskeyBegin(), 'preferred', ctrl.signal);
			waiting = false;
			status = 'Checking…';
			await tick();
			passkeyButton?.focus();
			const r = await twoFactor({ passkey: assertion });
			flash.notice = r.notice;
			flash.audit = r.audit;
			flow.pendingUntil = 0;
			await goto('/');
		} catch (err) {
			status = '';
			waiting = false;
			if (err instanceof PasskeyCancelled) {
				status = err.ours ? 'The passkey request was cancelled. Nothing was sent.' : 'The passkey request timed out or was closed. Nothing was sent.';
				statusIcon = 'info';
				await tick();
				passkeyButton?.focus();
				return;
			}
			if (!(err instanceof ApiError)) throw err;
			if (err.code === 'network') await fail(SIGN_IN_UNREACHABLE);
			else if (err.code === 'no_passkey') {
				offerPasskey = false;
				await fail(err.message);
			} else if (err.status === 401 && err.code === 'unauthenticated') {
				expired = true;
				await fail('This step expired or ran out of tries. Sign in again.');
			} else if (err.code === 'invalid_code') {
				const tries = err.triesLeft !== undefined ? ` ${err.triesLeft} ${err.triesLeft === 1 ? 'try' : 'tries'} left.` : '';
				await fail(`That passkey was not accepted.${tries}`);
			} else if (err.code === 'rate_limited') countdown.start(err.retryAfter ?? 60);
			else if (err.code === 'busy' || err.code === 'audit_unavailable') await fail('The server is busy. Try again in a moment. Nothing was changed.');
			else await fail(err.message);
		} finally {
			busy = false;
			cancel = undefined;
		}
	}

	/** "Not admin? Start again": forget the name typed on the password step (a plain link to /login; nothing is sent). */
	function startAgain() {
		flow.username = '';
		flow.pendingUntil = 0;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (refuse()) return;
		error = null;
		links = [];
		fieldError = {};
		status = '';
		statusIcon = undefined;
		const id = recoveryMode ? 'recovery' : 'code';
		const value = (recoveryMode ? recoveryCode : code).replace(/\s/g, '');
		if (!value || (!recoveryMode && !/^\d{6}$/.test(value))) {
			fieldError[id] = recoveryMode ? 'Enter one of your recovery codes.' : 'Enter the 6 digits from your app.';
			return fail(recoveryMode ? 'Enter a recovery code.' : 'Enter the 6-digit code.', [{ id, text: recoveryMode ? 'Recovery code' : 'Code from your authenticator' }]);
		}
		busy = true;
		status = 'Checking…';
		try {
			const r = await twoFactor(recoveryMode ? { recovery_code: value } : { code: value });
			flash.notice = r.notice;
			flash.audit = r.audit;
			flow.pendingUntil = 0;
			await goto('/');
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			// Codes are never kept after a failure.
			code = '';
			recoveryCode = '';
			if (err.code === 'network') await fail(recoveryMode ? unknownOutcome('if this recovery code is refused now, use another one') : SIGN_IN_UNREACHABLE);
			else if (err.code === 'code_reused') {
				fieldError[id] = 'That code was already used. Enter the next code your app shows.';
				await fail('That code was already used. Wait for the next one.', [{ id, text: recoveryMode ? 'Recovery code' : 'Code from your authenticator' }]);
			} else if (err.code === 'invalid_code') {
				const tries = err.triesLeft !== undefined ? ` ${err.triesLeft} ${err.triesLeft === 1 ? 'try' : 'tries'} left.` : '';
				fieldError[id] = recoveryMode ? 'That recovery code is not valid or was already used.' : 'That code is wrong. Enter the next code your app shows.';
				if (recoveryMode) await fail(`That recovery code is not valid or was already used.${tries}`, [{ id, text: 'Recovery code' }]);
				else await fail(`That code is wrong. Check your device's clock and try the next code.${tries}`, [{ id, text: 'Code from your authenticator' }]);
			}
			else if (err.status === 401 && err.code === 'unauthenticated') {
				expired = true;
				await fail('This step expired or ran out of tries. Sign in again.');
			} else if (err.code === 'rate_limited') countdown.start(err.retryAfter ?? 60);
			else if (err.code === 'busy' || err.code === 'audit_unavailable') await fail('The server is busy. Try again in a moment. Nothing was changed.');
			else await fail(err.message);
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Two-factor sign-in · ServerDock</title>
</svelte:head>

{#if waiting}
	<div class="waiting" aria-hidden="true"><StatusIcon name="fingerprint" /></div>
	<PageHeading>Waiting for your passkey</PageHeading>
{:else}
	<PageHeading>Two-factor sign-in</PageHeading>
	<p class="lede">
		{#if flow.username}Signing in as <strong>{flow.username}</strong>. {/if}
		{#if flow.pendingUntil > 0}You have 5 minutes to finish this step.{:else}This step is time-limited. If it runs out you will be asked to sign in again.{/if}
	</p>
{/if}

<!-- One status region for the whole page, never inside the if. -->
<Alerts bind:this={alerts} {error} {links} {status} {statusIcon} />

{#if waiting}
	<p class="lede" id="waiting-lede">Follow your browser's prompt. It may ask for a fingerprint, your face, the device's PIN, your phone or a security key.</p>
	<p class="submit"><button type="button" class="block" bind:this={cancelButton} onclick={cancelPasskey} aria-describedby="waiting-lede">Cancel</button></p>
	<p class="hint center passkey-hint">Nothing is sent until your device answers. The request ends by itself after 2 minutes.</p>
{:else}
{#if countdown.active}
	<div class="banner countdown"><p><StatusIcon name="warn" /> <span>Too many tries. Try again in {countdown.text} (minutes:seconds)</span></p></div>
{/if}

{#if expired}
	<p class="submit"><a class="button primary block" href="/login">Sign in again</a></p>
{:else}
	<form onsubmit={submit} aria-busy={busy} novalidate>
		{#if recoveryMode}
			<Field
				id="recovery"
				label="Recovery code"
				bind:value={recoveryCode}
				autocomplete="off"
				hint="One of the ten codes you saved at setup, like xxxx-xxxx-xxxx-xxxx. Each works once."
				error={fieldError.recovery}
			/>
		{:else}
			<OtpInput
				id="code"
				label="Code from your authenticator"
				bind:value={code}
				invalid={!!fieldError.code}
				describedby={fieldError.code ? 'code-error code-hint' : 'code-hint'}
			/>
			{#if fieldError.code}<p id="code-error" class="error center">{fieldError.code}</p>{/if}
			<p id="code-hint" class="hint center">The 6 digits your app shows now. Nothing is sent until you press Verify.</p>
		{/if}
		<button type="submit" class="primary block submit" aria-disabled={locked}>Verify</button>
	</form>
	<p class="center"><button type="button" class="link" onclick={toggleMode}>{recoveryMode ? 'Use my authenticator app instead' : 'Use a recovery code instead'}</button></p>
	{#if offerPasskey}
		<div class="divider" aria-hidden="true">or</div>
		<div data-testid="passkey-second-factor">
			<button type="button" class="block pk" bind:this={passkeyButton} onclick={usePasskey} aria-disabled={locked}><StatusIcon name="fingerprint" /> Use a passkey instead</button>
		</div>
	{/if}
	<p class="foot">Not admin? <a href="/login" onclick={startAgain}>Start again</a></p>
{/if}
{/if}
