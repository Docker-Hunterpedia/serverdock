<script lang="ts">
	// Joining by an invitation (plan 0039): the steps of setup without the setup token and the panel address. The link's token
	// is read from the URL fragment, taken out of the address bar at once, and kept in memory only: after a reload the person
	// opens the link again.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import EnrollStep from '../../../lib/EnrollStep.svelte';
	import Field from '../../../lib/Field.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import PasswordField from '../../../lib/PasswordField.svelte';
	import PasswordStrength from '../../../lib/PasswordStrength.svelte';
	import RecoveryCodes from '../../../lib/RecoveryCodes.svelte';
	import Stepper from '../../../lib/Stepper.svelte';
	import { ApiError, UNREACHABLE, joinBegin, joinComplete, unknownOutcome, type Enrollment } from '../../../lib/api';
	import { copyText } from '../../../lib/copy';
	import { Countdown, humanDuration } from '../../../lib/countdown.svelte';
	import { flash } from '../../../lib/flow.svelte';
	import { takeInviteToken } from '../../../lib/invite';

	// 'start' is before and while the link is read; 'dead' is a link that cannot be used; 'nolink' is this page without one.
	type Stage = 'start' | 'nolink' | 'dead' | 'account' | 'enroll' | 'recovery';
	let stage: Stage = $state('start');
	let token = '';
	let username = $state('');
	let password = $state('');
	let code = $state('');
	let enrollment: Enrollment | undefined = $state();
	let recovery: string[] = $state([]);
	let deadWhy = $state('');
	let busy = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let fieldError: Record<string, string> = $state({});
	let alerts: Alerts | undefined = $state();
	const countdown = new Countdown((m) => (status = m));
	const locked = $derived(busy || countdown.active);

	const STEPS = [{ label: 'Password' }, { label: 'Two-factor' }, { label: 'Recovery codes' }];
	const step = $derived(['account', 'enroll', 'recovery'].indexOf(stage));
	const title = $derived(
		{ start: 'Join ServerDock', nolink: 'Open your invitation link', dead: 'This invitation cannot be used', account: 'Choose your password', enroll: 'Add your authenticator app', recovery: 'Save your recovery codes' }[stage]
	);

	onMount(() => {
		token = takeInviteToken();
		if (token) void begin();
		else stage = 'nolink';
	});
	onDestroy(() => {
		countdown.stop();
		token = password = '';
	});
	/** Another invitation link typed into this tab. */
	function onHashChange() {
		const next = takeInviteToken();
		if (!next) return;
		token = next;
		password = code = '';
		enrollment = undefined;
		stage = 'start';
		void begin();
	}

	async function go(next: Stage) {
		stage = next;
		clear();
		await tick();
		document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
	}
	function clear() {
		error = null;
		links = [];
		fieldError = {};
		status = '';
	}
	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	/** `creating`: the request was the one that makes the account, so a lost answer leaves that unknown. */
	async function describe(e: unknown, creating = false): Promise<void> {
		if (!(e instanceof ApiError)) throw e;
		switch (e.code) {
			case 'network':
				return fail(creating ? unknownOutcome('your account may exist, so try to sign in; if you can, make new recovery codes under Settings, Security') : UNREACHABLE);
			case 'invalid_token':
				token = password = '';
				deadWhy = e.message;
				return go('dead');
			case 'enrollment_replaced':
				// The link was opened a second time (a reload, another tab): a new key, and the old one no longer works.
				if (await begin()) {
					await go('enroll');
					return fail('The link was opened again, so the earlier code no longer works. Delete that entry in your app and scan the new code.');
				}
				return;
			case 'invalid_code':
			case 'code_reused': {
				const msg = e.code === 'code_reused' ? 'That code was already used. Wait for the next one.' : "That code is wrong. Check your device's clock and try the next code your app shows.";
				fieldError = { code: msg };
				return fail(msg, [{ id: 'code', text: 'Code from your authenticator' }]);
			}
			case 'invalid_input':
				await go('account');
				fieldError = { password: e.message };
				return fail(e.message, [{ id: 'password', text: 'Password' }]);
			case 'rate_limited':
				countdown.start(e.retryAfter ?? 60);
				return;
			case 'busy':
			case 'audit_unavailable':
				return fail('The server is busy. Try again in a moment. Nothing was changed.');
			default:
				return fail(e.message);
		}
	}

	/** Reads who the link is for and a new authenticator key. */
	async function begin(): Promise<boolean> {
		if (busy && stage === 'start') return false;
		clear();
		const was = busy;
		busy = true;
		status = 'Reading your invitation…';
		try {
			const r = await joinBegin(token);
			({ username } = r);
			enrollment = r;
			status = '';
			// Also after "Try again": the new step is announced and has the keyboard.
			if (stage === 'start') await go('account');
			return true;
		} catch (e) {
			status = '';
			await describe(e);
			return false;
		} finally {
			busy = was;
		}
	}

	function refuse(): boolean {
		if (countdown.active) status = `Try again in ${humanDuration(countdown.remaining)}.`;
		return locked;
	}
	async function submitAccount(e: SubmitEvent) {
		e.preventDefault();
		if (refuse()) return;
		clear();
		const problem =
			password.toLowerCase() === username.toLowerCase()
				? 'The password must differ from the username.'
				: new TextEncoder().encode(password).length > 256
					? 'The password is longer than 256 bytes.'
					: [...password].length < 12
						? 'The password must have at least 12 characters.'
						: '';
		if (problem) {
			fieldError = { password: problem };
			return fail('Fix the highlighted field.', [{ id: 'password', text: 'Password' }]);
		}
		await go('enroll');
	}
	async function submitCode(e: SubmitEvent) {
		e.preventDefault();
		if (refuse() || !enrollment) return;
		clear();
		const c = code.replace(/\s/g, '');
		if (!/^\d{6}$/.test(c)) {
			fieldError = { code: 'Enter the 6 digits from your app.' };
			return fail('Enter the 6-digit code.', [{ id: 'code', text: 'Code from your authenticator' }]);
		}
		busy = true;
		status = 'Creating your account…';
		try {
			const done = await joinComplete({ token, enrollment_id: enrollment.enrollment_id, password, code: c });
			token = password = code = '';
			enrollment = undefined;
			recovery = done.recovery_codes ?? [];
			flash.audit = done.audit;
			await go('recovery');
		} catch (err) {
			status = '';
			code = '';
			await describe(err, true);
		} finally {
			busy = false;
		}
	}
	async function copy(text: string, what: string) {
		status = (await copyText(text)) ? `${what} copied.` : 'Could not copy. Select the text and copy it yourself.';
	}
	async function finish() {
		recovery = [];
		await goto('/');
	}
</script>

<svelte:head>
	<title>{title} · ServerDock</title>
</svelte:head>
<svelte:window onhashchange={onHashChange} />

{#if step >= 0}<Stepper label="Joining progress" steps={STEPS} current={step} />{/if}
<PageHeading>{title}</PageHeading>

<Alerts bind:this={alerts} {error} {links} {status} />
{#if countdown.active}
	<p class="banner countdown">Try again in {countdown.text} (minutes:seconds)</p>
{/if}

{#if stage === 'start'}
	{#if !busy}<div class="actions"><button type="button" class="primary" onclick={() => !refuse() && void begin()} aria-disabled={locked}>Try again</button></div>{/if}
{:else if stage === 'nolink'}
	<p>This page works from an invitation link. Open the link you were sent again, in full. If you had scanned a code here, delete that entry in your app: you will get a new one.</p>
	<p><a href="/login">Already have an account? Sign in</a></p>
{:else if stage === 'dead'}
	<p>{deadWhy}</p>
	<p><a href="/login">Already have an account? Sign in</a></p>
{:else if stage === 'account'}
	<form onsubmit={submitAccount} aria-busy={busy} novalidate>
		<p>You were invited as a member. Choose a password now; you add an authenticator app next. Nothing is saved until that step.</p>
		<Field id="username" label="Username" value={username} autocomplete="username" readonly hint="Chosen by whoever invited you." />
		<PasswordField id="password" label="Password" bind:value={password} autocomplete="new-password" describedby="pw-strength pw-rules" error={fieldError.password} />
		<PasswordStrength {password} {username} />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={locked}>Continue</button>
		</div>
	</form>
{:else if stage === 'enroll' && enrollment}
	<form onsubmit={submitCode} aria-busy={busy} novalidate>
		<EnrollStep {enrollment} {username} bind:code error={fieldError.code} submit="Create account" oncopy={copy} />
		<div class="actions">
			<button type="button" onclick={() => go('account')}>Back</button>
			<button type="submit" class="primary" aria-disabled={locked}>Create account</button>
		</div>
	</form>
{:else if stage === 'recovery'}
	<RecoveryCodes
		codes={recovery}
		lead="Your account is created and you are signed in. If you lose your authenticator, each of these codes signs you in once. Keep them somewhere safe and private. They are shown only now."
		onstatus={(m) => (status = m)}
		onfinish={finish}
	/>
{/if}
