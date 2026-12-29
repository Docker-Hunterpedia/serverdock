<script lang="ts">
	// The steps of an account made with a one-time secret: joining by an invitation (plan 0039) and a new login after
	// `serverdock admin reset-login` (plan 0055). Setup's steps without the setup token and the panel address. An invitation's
	// token is read from the URL fragment and taken out of the address bar at once; a reset code is typed, so it reaches no
	// history or log. Both are kept in memory only.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import EnrollStep from './EnrollStep.svelte';
	import Field from './Field.svelte';
	import GuideLink from './GuideLink.svelte';
	import { docUrl } from './site';
	import PageHeading from './PageHeading.svelte';
	import PasswordField from './PasswordField.svelte';
	import PasswordStrength from './PasswordStrength.svelte';
	import RecoveryCodes from './RecoveryCodes.svelte';
	import Stepper from './Stepper.svelte';
	import { ApiError, UNREACHABLE, joinBegin, joinComplete, resetBegin, resetComplete, unknownOutcome, type Enrollment } from './api';
	import { copyText } from './copy';
	import { Countdown, humanDuration } from './countdown.svelte';
	import { flash } from './flow.svelte';
	import { takeInviteToken } from './invite';

	let { mode }: { mode: 'join' | 'reset' } = $props();
	// svelte-ignore state_referenced_locally
	const reset = mode === 'reset';
	const LOST_LOGIN = docUrl('guides/lost-login/');

	// 'code' is where a reset code is typed; 'start' is before and while the link is read; 'dead' is a link that cannot be used; 'nolink' is this page without one.
	type Stage = 'code' | 'start' | 'nolink' | 'dead' | 'account' | 'enroll' | 'recovery';
	let stage: Stage = $state(reset ? 'code' : 'start');
	let typed = $state('');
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
		{ code: 'Set up a new login', start: 'Join ServerDock', nolink: 'Open your invitation link', dead: 'This invitation cannot be used', account: reset ? 'Choose a new password' : 'Choose your password', enroll: 'Add your authenticator app', recovery: 'Save your recovery codes' }[stage]
	);

	onMount(() => {
		if (reset) return;
		token = takeInviteToken();
		if (token) void begin();
		else stage = 'nolink';
	});
	onDestroy(() => {
		countdown.stop();
		token = typed = password = '';
	});
	/** Another invitation link typed into this tab. */
	function onHashChange() {
		if (reset) return;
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
				return fail(creating ? unknownOutcome(`${reset ? 'your new login may work' : 'your account may exist'}, so try to sign in; if you can, make new recovery codes under Settings, Security`) : UNREACHABLE);
			case 'invalid_token':
				token = password = '';
				if (reset) {
					// A code can be typed again, so this is not the end of the page.
					code = '';
					enrollment = undefined;
					await go('code');
					fieldError = { 'reset-code': e.message };
					return fail(e.message, [{ id: 'reset-code', text: 'Reset code' }]);
				}
				deadWhy = e.message;
				return go('dead');
			case 'reset_not_applied':
				// The code is right and stays where it is: the server has not carried the reset out yet.
				return fail('Your code is right, but the reset is not carried out yet: your old login still works. Try again in a moment.');
			case 'enrollment_replaced':
				// The link was opened a second time (a reload, another tab): a new key, and the old one no longer works.
				if (await begin()) {
					await go('enroll');
					return fail(`The ${reset ? 'reset code was used' : 'link was opened'} again, so the earlier ${reset ? 'authenticator key' : 'code'} no longer works. Delete that entry in your app and scan the new code.`);
				}
				return;
			case 'invalid_code':
			case 'code_reused': {
				const msg = e.code === 'code_reused' ? 'That code was already used. Wait for the next one.' : "That code is wrong. Check your device's clock and try the next code your app shows.";
				// After a reset the app can hold two entries with one name; the old one's codes no longer work.
				const full = reset ? `${msg} Use the new entry: codes of an older ServerDock entry no longer work.` : msg;
				fieldError = { code: full };
				return fail(full, [{ id: 'code', text: 'Code from your authenticator' }]);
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
		status = reset ? 'Checking the code…' : 'Reading your invitation…';
		try {
			const r = await (reset ? resetBegin : joinBegin)(token);
			({ username } = r);
			enrollment = r;
			status = '';
			// Also after "Try again": the new step is announced and has the keyboard.
			if (stage === 'start' || stage === 'code') await go('account');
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
	async function submitResetCode(e: SubmitEvent) {
		e.preventDefault();
		if (refuse()) return;
		clear();
		token = typed.trim();
		if (!token) {
			fieldError = { 'reset-code': 'Paste the reset code.' };
			return fail('Paste the reset code.', [{ id: 'reset-code', text: 'Reset code' }]);
		}
		if (await begin()) typed = '';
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
		status = reset ? 'Saving your new login…' : 'Creating your account…';
		try {
			const done = await (reset ? resetComplete : joinComplete)({ token, enrollment_id: enrollment.enrollment_id, password, code: c });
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

{#if step >= 0}<Stepper label={reset ? 'New login progress' : 'Joining progress'} steps={STEPS} current={step} />{/if}
<PageHeading>{title}</PageHeading>

<Alerts bind:this={alerts} {error} {links} {status} />
{#if countdown.active}
	<p class="banner countdown">Try again in {countdown.text} (minutes:seconds)</p>
{/if}

{#if stage === 'code'}
	<form onsubmit={submitResetCode} aria-busy={busy} novalidate>
		<p>The person who runs your server makes a reset code for you with <code>serverdock admin reset-login</code>. It works once, for one hour.</p>
		<Field id="reset-code" label="Reset code" bind:value={typed} noManager error={fieldError['reset-code']} />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={locked}>Continue</button>
		</div>
	</form>
	<p><a class="standalone" href="/login">Back to sign in</a></p>
	<p><GuideLink href={LOST_LOGIN} about="a lost login" /></p>
{:else if stage === 'start'}
	{#if !busy}<div class="actions"><button type="button" class="primary" onclick={() => !refuse() && void begin()} aria-disabled={locked}>Try again</button></div>{/if}
{:else if stage === 'nolink'}
	<p>This page works from an invitation link. Open the link you were sent again, in full. If you had scanned a code here, delete that entry in your app: you will get a new one.</p>
	<p><a class="standalone" href="/login">Already have an account? Sign in</a></p>
{:else if stage === 'dead'}
	<p>{deadWhy}</p>
	<p><a class="standalone" href="/login">Already have an account? Sign in</a></p>
{:else if stage === 'account'}
	<form onsubmit={submitAccount} aria-busy={busy} novalidate>
		<p>{reset ? 'Choose a new password now' : 'You were invited as a member. Choose a password now'}; you add an authenticator app next. Nothing is saved until that step.{#if reset} Keep the reset code until you finish: after a reload, paste it again.{/if}</p>
		{#if reset}<p class="hint">The old password, authenticator, passkeys and API tokens no longer work.</p>{/if}
		<Field id="username" label="Username" value={username} autocomplete="username" readonly hint={reset ? 'Your account stays the same.' : 'Chosen by whoever invited you.'} />
		<PasswordField id="password" label="Password" bind:value={password} autocomplete="new-password" describedby="pw-strength pw-rules" error={fieldError.password} />
		<PasswordStrength {password} {username} />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={locked}>Continue</button>
		</div>
	</form>
{:else if stage === 'enroll' && enrollment}
	<form onsubmit={submitCode} aria-busy={busy} novalidate>
		{#if reset}<p>Your app may still show the old ServerDock entry. Delete it first: its codes no longer work.</p>{/if}
		<EnrollStep {enrollment} {username} bind:code error={fieldError.code} submit={reset ? 'Save new login' : 'Create account'} oncopy={copy} />
		<div class="actions">
			<button type="button" onclick={() => go('account')}>Back</button>
			<button type="submit" class="primary" aria-disabled={locked}>{reset ? 'Save new login' : 'Create account'}</button>
		</div>
	</form>
{:else if stage === 'recovery'}
	<RecoveryCodes
		codes={recovery}
		lead={`${reset ? 'Your new login is saved' : 'Your account is created'} and you are signed in. If you lose your authenticator, each of these codes signs you in once. Keep them somewhere safe and private. They are shown only now.`}
		onstatus={(m) => (status = m)}
		onfinish={finish}
	/>
{/if}
