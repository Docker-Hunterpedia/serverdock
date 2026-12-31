<script lang="ts">
	import { docUrl } from '../../../lib/site';
	import { goto } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
	import { ApiError, login, SIGN_IN_UNREACHABLE, passkeyBegin, passkeyLogin } from '../../../lib/api';
	import { getPasskey, PasskeyCancelled, passkeySupported } from '../../../lib/passkey';
	import { Countdown, humanDuration } from '../../../lib/countdown.svelte';
	import { flash, flow } from '../../../lib/flow.svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Field from '../../../lib/Field.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import PasswordField from '../../../lib/PasswordField.svelte';
	import RestoreHelp from '../../../lib/RestoreHelp.svelte';
	import { RESTORE_HELP } from '../../../lib/restore';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import type { IconName } from '../../../lib/mark';

	// The certificate check the footer points to (plan 0025 M3: the page prints the address it was reached on, never a fingerprint).
	const LOST_LOGIN = docUrl('guides/lost-login/');
	const CERT_CHECK_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/security.md';

	let { data }: { data: { passkey?: boolean } } = $props();
	// Offered only on the panel domain (the server says so) in a browser that can do it (plan 0013).
	const offerPasskey = $derived(data.passkey === true && passkeySupported());
	// After a restore the old password counts: said until this tab has signed in again.
	const restoreSince = typeof sessionStorage !== 'undefined' ? sessionStorage.getItem(RESTORE_HELP) : null;
	let username = $state(flow.username);
	let password = $state('');
	let busy = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let statusIcon: IconName | undefined = $state();
	let waiting = $state(false);
	let cancel: AbortController | undefined;
	let passkeyButton: HTMLButtonElement | undefined = $state();
	let cancelButton: HTMLButtonElement | undefined = $state();
	let pw: PasswordField | undefined = $state();
	let fieldError: Record<string, string> = $state({});
	let alerts: Alerts | undefined = $state();
	// 403 sign_in_elsewhere: signing in on this address is switched off; the secure address is the way in.
	let elsewhere: { url?: string } | undefined = $state();
	const countdown = new Countdown((m) => (status = m));
	onDestroy(() => {
		countdown.stop();
		cancel?.abort(); // leaving the page ends a passkey request that is still waiting
	});
	const locked = $derived(busy || countdown.active);
	function refuse(): boolean {
		if (countdown.active) status = `Try again in ${humanDuration(countdown.remaining)}.`;
		return locked;
	}

	let wrongPassword = $state(false);
	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		error = msg;
		links = l;
		pw?.hide();
		await tick();
		alerts?.focus();
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		pw?.hide(); // never left showing after a press of Sign in, even when the press is refused or rate limited
		if (refuse()) return;
		error = null;
		links = [];
		fieldError = {};
		status = '';
		statusIcon = undefined;
		wrongPassword = false;
		const problems: { id: string; text: string }[] = [];
		if (!username.trim()) {
			fieldError.username = 'Enter your username.';
			problems.push({ id: 'username', text: 'Username' });
		}
		if (!password) {
			fieldError.password = 'Enter your password.';
			problems.push({ id: 'password', text: 'Password' });
		}
		if (problems.length) return fail('Fill in both fields.', problems);
		busy = true;
		status = 'Signing in…';
		try {
			const r = await login(username.trim(), password);
			flow.username = username.trim();
			flow.pendingUntil = Date.now() + r.expires_in * 1000;
			password = '';
			pw?.hide();
			await goto('/login/2fa');
		} catch (err) {
			status = '';
			password = ''; // passwords are never kept after a failure; the username is
			if (!(err instanceof ApiError)) throw err;
			if (err.code === 'sign_in_elsewhere') {
				elsewhere = { url: err.signInUrl };
				await tick();
				document.getElementById('elsewhere-h')?.focus();
			}
			else if (err.code === 'network') await fail(SIGN_IN_UNREACHABLE);
			else if (err.code === 'rate_limited') countdown.start(err.retryAfter ?? 60);
			else if (err.code === 'busy' || err.code === 'audit_unavailable') await fail('The server is busy. Try again in a moment. Nothing was changed.');
			else {
				wrongPassword = err.code === 'invalid_credentials';
				await fail(err.message, wrongPassword ? [{ id: 'password', text: 'Type the password again' }] : []);
			}
		} finally {
			busy = false;
		}
	}

	/** Cancel while the browser's passkey sheet is open: abort() with no reason, so the browser rejects with an AbortError. */
	function cancelPasskey() {
		cancel?.abort();
	}

	async function signInWithPasskey() {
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
			const assertion = await getPasskey(await passkeyBegin(), 'required', ctrl.signal);
			waiting = false; // answered: Cancel has nothing left to cancel
			status = 'Signing in…';
			await tick();
			passkeyButton?.focus();
			const r = await passkeyLogin(assertion);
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
			else if (err.code === 'rate_limited') countdown.start(err.retryAfter ?? 60);
			else if (err.code === 'busy' || err.code === 'audit_unavailable') await fail('The server is busy. Try again in a moment. Nothing was changed.');
			else await fail(err.message);
		} finally {
			busy = false;
			cancel = undefined;
		}
	}
</script>

<svelte:head>
	<title>Sign in · ServerDock</title>
</svelte:head>

{#if waiting}
	<div class="waiting" aria-hidden="true"><StatusIcon name="fingerprint" /></div>
	<PageHeading>Waiting for your passkey</PageHeading>
{:else}
	<PageHeading>Sign in</PageHeading>
{/if}

<!-- One status region for the whole page, never inside the if: a region that is added with its text is often not announced. -->
<Alerts bind:this={alerts} {error} {links} {status} {statusIcon} />

{#if waiting}
	<p class="lede" id="waiting-lede">Follow your browser's prompt. It may ask for a fingerprint, your face, the device's PIN, your phone or a security key.</p>
	<p class="submit"><button type="button" class="block" bind:this={cancelButton} onclick={cancelPasskey} aria-describedby="waiting-lede">Cancel</button></p>
	<p class="hint center passkey-hint">Nothing is sent until your device answers. The request ends by itself after 2 minutes.</p>
{:else if elsewhere}
	<section class="banner" data-testid="sign-in-elsewhere" aria-labelledby="elsewhere-h">
		<h2 id="elsewhere-h" tabindex="-1">The panel's secure address</h2>
		<p>We did not sign you in. Sign in at the panel's secure address.</p>
		<p>{#if elsewhere.url}<a class="button primary block" href={elsewhere.url}>Sign in at {elsewhere.url}</a>{:else}Sign in at the panel's domain.{/if}</p>
		<p class="hint">Signing in on the IP address is switched off while the secure address works. You can still sign in on this server itself, for example through an SSH tunnel to https://localhost.</p>
	</section>
{:else}
{#if countdown.active}
	<div class="banner countdown"><p><StatusIcon name="warn" /> <span>Too many tries. Try again in {countdown.text} (minutes:seconds)</span></p></div>
{/if}

<form onsubmit={submit} aria-busy={busy} novalidate>
	<Field id="username" label="Username" bind:value={username} autocomplete="username" error={fieldError.username} />
	<PasswordField bind:this={pw} id="password" label="Password" bind:value={password} autocomplete="current-password" error={fieldError.password} invalid={wrongPassword} />
	<button type="submit" class="primary block submit" aria-disabled={locked ? 'true' : undefined}>Sign in</button>
</form>
{#if offerPasskey}
	<div class="divider" aria-hidden="true">or</div>
	<div data-testid="passkey-sign-in">
		<button type="button" class="block pk" bind:this={passkeyButton} onclick={signInWithPasskey} aria-disabled={locked ? 'true' : undefined} aria-describedby="passkey-hint"><StatusIcon name="fingerprint" /> Sign in with a passkey</button>
		<p class="hint passkey-hint" id="passkey-hint">No password or code needed. Your device may ask for a fingerprint, your face, its PIN or a security key.</p>
	</div>
{/if}
{#if restoreSince !== null}<RestoreHelp since={restoreSince} />{/if}
<details class="help">
	<summary>Can't sign in?</summary>
	<p>Lost your authenticator? Sign in with your password and a recovery code.</p>
	<p>Forgot your password? Ask an administrator.</p>
	<p>No administrator can help? Whoever manages the server runs:</p>
	<pre><code>sudo -u serverdock serverdock admin reset-login &lt;your username&gt;</code></pre>
	<p><a class="standalone" href="/reset">I have a reset code</a></p>
	<p><a class="standalone" href={LOST_LOGIN} target="_blank" rel="noopener noreferrer">Lost login guide<span class="sr"> (opens in a new tab)</span></a></p>
</details>
<p class="foot"><span class="host" data-testid="auth-host">{location.host}</span><span aria-hidden="true">·</span><a href={CERT_CHECK_URL} target="_blank" rel="noopener noreferrer">How to check this page is your server (opens GitHub)</a></p>
{/if}
