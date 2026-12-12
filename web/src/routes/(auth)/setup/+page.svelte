<script lang="ts">
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, NETWORK_MESSAGE, runAction, setStepUpHandler, setupComplete, setupEnroll, withStepUp, type Enrollment, type SignedIn } from '../../../lib/api';
	import { Countdown, humanDuration } from '../../../lib/countdown.svelte';
	import { copyText } from '../../../lib/copy';
	import { flash } from '../../../lib/flow.svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import DnsResult from '../../../lib/DnsResult.svelte';
	import Field from '../../../lib/Field.svelte';
	import OtpInput from '../../../lib/OtpInput.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import PasswordField from '../../../lib/PasswordField.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';
	import Stepper from '../../../lib/Stepper.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import { checkDomain, checkFailure, dnsAnnouncement, recordsHint, rememberAddrs, type DnsCheck, type PanelSet } from '../../../lib/domains';
	import { passwordStrength } from '../../../lib/password';
	import Qr from '../../../lib/Qr.svelte';
	import RecoveryCodes from '../../../lib/RecoveryCodes.svelte';

	let { data } = $props();

	type Stage = 'token' | 'account' | 'enroll' | 'recovery' | 'address' | 'done';
	let stage: Stage = $state('token');
	let token = $state('');
	let username = $state('admin');
	let password = $state('');
	let code = $state('');
	let enrollment: Enrollment | undefined = $state();
	let recovery: string[] = $state([]);
	let signedIn: SignedIn | undefined;
	let recoveryCount = $state(0);
	// Step 5 (optional): the panel address. `saved` is the domain once panel.set_domain worked.
	let choice: 'domain' | 'ip' = $state('domain');
	let panelDomain = $state('');
	let dns: DnsCheck | undefined = $state();
	let checking = $state(false);
	let saved = $state('');
	let stepUp: StepUpDialog | undefined = $state();

	let busy = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let fieldError: Record<string, string> = $state({});
	let alerts: Alerts | undefined = $state();
	let tokenEl: HTMLInputElement | undefined = $state();
	const countdown = new Countdown((m) => (status = m));
	onMount(() => {
		setStepUpHandler(() => stepUp?.ask(`to set ${panelDomain.trim().toLowerCase()} as the panel address`, 'Use this domain') ?? Promise.resolve(false));
		if (data.loadError) error = data.loadError; // the page's one assertive region
	});
	onDestroy(() => {
		countdown.stop();
		setStepUpHandler(undefined);
	});

	const st = $derived(data.status);
	const STEPS = [{ label: 'Setup token' }, { label: 'Admin account' }, { label: 'Two-factor' }, { label: 'Recovery codes' }, { label: 'Panel address', optional: true }, { label: 'Done' }];
	const step = $derived(['token', 'account', 'enroll', 'recovery', 'address', 'done'].indexOf(stage));
	const title = $derived(
		{
			token: 'Prove you own this server',
			account: 'Choose the admin sign-in',
			enroll: 'Add your authenticator app',
			recovery: 'Save your recovery codes',
			address: 'Give the panel an address',
			done: 'ServerDock is ready'
		}[stage]
	);
	const strength = $derived(passwordStrength(password, username));
	const expires = $derived(st?.token_expires_at ? new Date(st.token_expires_at) : null);
	const utc = (d: Date) => d.toISOString().slice(11, 16) + ' UTC';
	const utcSeconds = (iso: string) => iso.slice(11, 19) + ' UTC';
	const grouped = $derived((enrollment?.secret ?? '').replace(/\s/g, '').replace(/(.{4})/g, '$1 ').trim());
	const locked = $derived(busy || countdown.active);
	/** A locked submit does nothing, but says why: the time left during a back-off. */
	function refuse(): boolean {
		if (countdown.active) status = `Try again in ${humanDuration(countdown.remaining)}.`;
		return locked;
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

	/** One plain message per error, A6. Returns true when it was handled here. */
	async function describe(e: unknown, where: Stage): Promise<void> {
		if (!(e instanceof ApiError)) throw e;
		switch (e.code) {
			case 'network':
				return fail(NETWORK_MESSAGE);
			case 'invalid_token':
			case 'setup_token_expired':
			case 'token_consumed':
				await go('token');
				fieldError = { token: e.message };
				return fail(e.message, [{ id: 'token', text: 'Setup token' }]);
			case 'enrollment_replaced':
				await go('account');
				return fail(e.message);
			case 'invalid_code':
			case 'code_reused': {
				const server = st ? ` The server's time is ${utcSeconds(st.server_time)} when this page loaded; if your device's clock is far from that, fix it and try again.` : '';
				const msg = e.code === 'code_reused' ? 'That code was already used. Wait for the next one.' : `That code is wrong. Try the next code your app shows.${server}`;
				fieldError = { code: msg };
				return fail(msg, [{ id: 'code', text: 'Code from your authenticator' }]);
			}
			case 'invalid_input':
				if (where === 'enroll') {
					await go('account');
					fieldError = /password/i.test(e.message) ? { password: e.message } : { username: e.message };
					return fail(e.message, [{ id: /password/i.test(e.message) ? 'password' : 'username', text: /password/i.test(e.message) ? 'Password' : 'Username' }]);
				}
				return fail(e.message);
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

	async function submitToken(e: SubmitEvent) {
		e.preventDefault();
		if (refuse()) return;
		clear();
		token = token.trim();
		if (!token) {
			fieldError = { token: 'Enter the setup token.' };
			return fail('Enter the setup token to continue.', [{ id: 'token', text: 'Setup token' }]);
		}
		await go('account');
	}

	async function submitAccount(e: SubmitEvent) {
		e.preventDefault();
		if (refuse()) return;
		clear();
		const u = username.trim();
		const problems: { id: string; text: string }[] = [];
		if (!u) {
			fieldError.username = 'Enter a username.';
			problems.push({ id: 'username', text: 'Username' });
		} else if (!/^[A-Za-z0-9._@-]{1,64}$/.test(u)) {
			fieldError.username = 'Use 1 to 64 letters, digits and . _ - @ only.';
			problems.push({ id: 'username', text: 'Username' });
		}
		if (password.toLowerCase() === u.toLowerCase() && u) {
			fieldError.password = 'The password must differ from the username.';
			problems.push({ id: 'password', text: 'Password' });
		} else if (new TextEncoder().encode(password).length > 256) {
			fieldError.password = 'The password is longer than 256 bytes.';
			problems.push({ id: 'password', text: 'Password' });
		} else if ([...password].length < 12) {
			fieldError.password = 'The password must have at least 12 characters.';
			problems.push({ id: 'password', text: 'Password' });
		}
		if (problems.length) return fail('Fix the highlighted fields.', problems);
		username = u;
		busy = true;
		status = 'Checking…';
		try {
			enrollment = await setupEnroll(token, u);
			status = '';
			await go('enroll');
		} catch (err) {
			status = '';
			await describe(err, 'account');
		} finally {
			busy = false;
		}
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
		status = 'Creating the account…';
		try {
			signedIn = await setupComplete({ token, enrollment_id: enrollment.enrollment_id, username, password, code: c });
			recovery = signedIn.recovery_codes ?? [];
			recoveryCount = recovery.length;
			password = '';
			token = '';
			code = '';
			status = '';
			await go('recovery');
		} catch (err) {
			status = '';
			code = '';
			await describe(err, 'enroll');
		} finally {
			busy = false;
		}
	}

	const clipboardHint = 'Clipboard history apps may keep a copy of what you copy here. Typing the key into your app is safer.';

	async function copy(text: string, what: string) {
		status = (await copyText(text)) ? `${what} copied.` : `Could not copy. Select the text and copy it yourself.`;
	}
	async function afterCodes() {
		recovery = []; // shown once, then gone from the page
		await go('address');
	}

	async function checkDns() {
		const n = panelDomain.trim().toLowerCase();
		clear();
		if (!n) {
			fieldError = { panel: 'Enter a domain name such as panel.example.com.' };
			return fail('Enter a domain name first, then check its DNS.', [{ id: 'panel', text: 'Panel domain' }]);
		}
		checking = true;
		dns = undefined;
		status = `Checking DNS for ${n}…`;
		try {
			const r = await checkDomain(n);
			rememberAddrs(r);
			dns = r;
			status = '';
			await tick();
			status = dnsAnnouncement(r);
		} catch (e) {
			status = '';
			await fail(e instanceof ApiError ? checkFailure(e) : NETWORK_MESSAGE);
		} finally {
			checking = false;
		}
	}

	async function submitAddress(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		clear();
		if (choice === 'ip') return go('done');
		const n = panelDomain.trim().toLowerCase();
		if (!n) {
			fieldError = { panel: 'Enter a domain name such as panel.example.com.' };
			return fail('Enter a domain name, or choose to keep the IP address.', [{ id: 'panel', text: 'Panel domain' }]);
		}
		busy = true;
		status = `Saving the panel domain ${n}…`;
		try {
			await withStepUp(() => runAction<PanelSet>('panel.set_domain', { domain: n }));
			saved = n;
			status = '';
			await go('done');
		} catch (err) {
			status = '';
			if (err instanceof ApiError && (err.status === 400 || err.status === 409)) {
				fieldError = { panel: err.message };
				await fail('The panel domain was not changed.', [{ id: 'panel', text: `Panel domain: ${err.message}` }]);
			} else if (err instanceof ApiError) await fail(err.message);
			else if (err instanceof Cancelled) status = 'Cancelled. Nothing was changed.'; // the dialog already returned focus to the button
			else throw err;
		} finally {
			busy = false;
		}
	}
	async function skipAddress() {
		saved = '';
		await go('done');
	}
	async function finish() {
		flash.audit = signedIn?.audit;
		await goto('/');
	}
</script>

<svelte:head>
	<title>{title} · ServerDock</title>
</svelte:head>

{#if stage === 'address'}<StepUpDialog bind:this={stepUp} />{/if}
<Stepper steps={STEPS} current={step} />
<PageHeading>{title}</PageHeading>

<Alerts bind:this={alerts} {error} {links} {status} />
{#if countdown.active}
	<p class="banner countdown">Try again in {countdown.text} (minutes:seconds)</p>
{/if}

{#if stage === 'token'}
	<form onsubmit={submitToken} aria-busy={busy} novalidate>
		<p>ServerDock wrote a one-time setup token to a file on this server, so only someone with access to the server can read it.</p>
		{#if st?.token_file}
			<p id="where">Read it on the server with:</p>
			<div class="codeblock" role="group" aria-labelledby="where">
				<code>sudo cat {st.token_file}</code>
				<button type="button" onclick={() => copy(`sudo cat ${st.token_file}`, 'Command')}>Copy command</button>
			</div>
		{/if}
		<p id="expiry">
			{#if expires}
				This token works until {utc(expires)}. After that, restart ServerDock to get a new one.
			{:else}
				There is no setup token right now. Restart ServerDock to get a new one.
			{/if}
		</p>
		<p>
			Before you type it, check this page's certificate: compare its details with the fingerprint ServerDock printed in its log when it started, or open this page through an SSH tunnel.
			<a href="https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/security.md" rel="noopener">How to check (opens GitHub)</a>
		</p>
		<Field id="token" label="Setup token" bind:value={token} bind:el={tokenEl} autocomplete="off" describedby="expiry" hint="Paste the whole line from the file. It starts with sd_setup_." error={fieldError.token} />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={locked}>Continue</button>
		</div>
	</form>
{:else if stage === 'account'}
	<form onsubmit={submitAccount} aria-busy={busy} novalidate>
		<p>You will add an authenticator app next. Nothing is saved until that step.</p>
		<Field id="username" label="Username" bind:value={username} autocomplete="username" hint="Letters, digits and . _ - @ only." error={fieldError.username} />
		<PasswordField
			id="password"
			label="Password"
			bind:value={password}
			autocomplete="new-password"
			describedby="pw-strength pw-rules"
			error={fieldError.password}
		/>
		<div class="strength" aria-hidden="true">
			{#each [1, 2, 3, 4] as n (n)}<i class:on={strength.segments >= n}></i>{/each}
		</div>
		<p class="hint" id="pw-strength">{#if strength.count}<b>{strength.word}:</b> {strength.count} {strength.count === 1 ? 'character' : 'characters'}.{' '}{/if}A few ordinary words work well.</p>
		<ul class="rules" role="list" id="pw-rules" aria-label="Password rules">
			{#each strength.rules as r (r.text)}
				<li class:met={r.met}>
					{#if r.met}<StatusIcon name="ok" />{:else}<span class="g" aria-hidden="true">○</span>{/if}
					{r.text} <span class="s">{r.met ? 'Met' : 'Not yet'}</span>
				</li>
			{/each}
		</ul>
		<p class="hint">No other rules.</p>
		<div class="actions">
			<button type="button" onclick={() => go('token')}>Back</button>
			<button type="submit" class="primary" aria-disabled={locked}>Continue</button>
		</div>
	</form>
{:else if stage === 'enroll' && enrollment}
	<form onsubmit={submitCode} aria-busy={busy} novalidate>
		<p>Any app that shows 6-digit codes works, including most password managers.</p>
		<div class="enroll">
			<Qr text={enrollment.otpauth_uri} label="QR code for your authenticator app. It holds the same key as the text below." />
			<ol class="howto">
				<li>In your app, add an account and scan this QR code.</li>
				<li>Can't scan? Type the key below instead.</li>
				<li>Enter the 6-digit code the app shows.</li>
			</ol>
		</div>
		<p id="key-label" class="hint">Setup key for {username}</p>
		<div class="codeblock" role="group" aria-labelledby="key-label">
			<code>{grouped}</code>
			<button type="button" onclick={() => copy(enrollment!.secret, 'Key')}>Copy key</button>
		</div>
		<p class="hint">{clipboardHint}</p>
		<p>
			On this device? <a href={enrollment.otpauth_uri}>Open in authenticator app on this device</a>
		</p>
		<OtpInput id="code" label="Code from your authenticator" bind:value={code} invalid={!!fieldError.code} describedby={fieldError.code ? 'code-error code-hint' : 'code-hint'} />
		{#if fieldError.code}<p id="code-error" class="error center">{fieldError.code}</p>{/if}
		<p id="code-hint" class="hint center">Nothing is sent until you press Create account.</p>
		<p class="hint">Want a passkey too? Passkeys work only at the panel's domain. Once you have one (step 5, or later), add a passkey in Settings › Security.</p>
		<div class="actions">
			<button type="button" onclick={() => go('account')}>Back</button>
			<button type="submit" class="primary" aria-disabled={locked}>Create account</button>
		</div>
	</form>
{:else if stage === 'recovery'}
	<RecoveryCodes
		codes={recovery}
		lead="The account is created and you are signed in. If you lose your authenticator, each of these codes signs you in once. Keep them somewhere safe and private. They are shown only now."
		onstatus={(m) => (status = m)}
		onfinish={afterCodes}
	/>
{:else if stage === 'address'}
	<form onsubmit={submitAddress} aria-busy={busy} novalidate>
		<p>With a domain the browser stops warning about the certificate, and you can sign in with a passkey. You can also do this later in Settings › Panel.</p>
		<fieldset>
			<legend>How will you reach the panel?</legend>
			<label class="choice"><input type="radio" name="addr" value="domain" bind:group={choice} /> <b>Use a domain (recommended)</b></label>
			{#if choice === 'domain'}
				<Field
					id="panel"
					label="Panel domain"
					bind:value={panelDomain}
					autocomplete="off"
					inputmode="text"
					hint="Point it at this server first: {recordsHint()}. Do not use a name an app already uses."
					error={fieldError.panel}
				/>
				<div class="actions">
					<button type="button" onclick={checkDns} aria-disabled={checking}>Check DNS</button>
				</div>
				{#if dns}<DnsResult result={dns} />{/if}
			{/if}
			<label class="choice"><input type="radio" name="addr" value="ip" bind:group={choice} /> <b>Keep the IP address for now</b></label>
			{#if choice === 'ip'}<p class="hint">The browser keeps warning about the self-signed certificate, and passkeys cannot be used. The Overview's Getting started list reminds you.</p>{/if}
		</fieldset>
		<p class="hint">Once the domain has a trusted certificate, signing in on the IP address is switched off. An SSH tunnel always works.</p>
		<div class="actions">
			<button type="button" class="link" onclick={skipAddress}>Skip for now</button>
			<button type="submit" class="primary" aria-disabled={busy}>{choice === 'domain' ? 'Save and continue' : 'Continue'}</button>
		</div>
	</form>
{:else if stage === 'done'}
	<ul class="summary" role="list" aria-label="What was set up">
		<li><span class="st"><StatusIcon name="ok" /> Done</span><span>Admin account <b>{username}</b></span></li>
		<li><span class="st"><StatusIcon name="ok" /> Done</span><span>Two-factor with an authenticator app</span></li>
		{#if recoveryCount > 0}
			<li><span class="st"><StatusIcon name="ok" /> Done</span><span>{recoveryCount} recovery codes saved</span></li>
		{:else}
			<li><span class="st"><StatusIcon name="error" /> Problem</span><span>No recovery codes were shown<small>Make new ones in Settings › Security before you rely on this account.</small></span></li>
		{/if}
		{#if saved}
			<li><span class="st"><span aria-hidden="true">…</span> Waiting</span><span>Panel domain <b>{saved}</b><small>Getting a certificate. The IP address keeps working until it arrives. Check progress in Settings › Panel.</small></span></li>
		{:else}
			<li><span class="st"><span aria-hidden="true">○</span> Skipped</span><span>Panel domain<small>Not set. Set it later in Settings › Panel.</small></span></li>
		{/if}
	</ul>
	<div class="actions">
		<button type="button" class="primary" onclick={finish}>Go to the Overview</button>
	</div>
{/if}

<style>
	.strength {
		display: grid;
		grid-template-columns: repeat(4, 1fr);
		gap: 4px;
		margin-top: 0.5rem;
	}
	.strength i {
		height: 6px;
		border-radius: 3px;
		background: var(--bg);
		border: 1px solid var(--muted);
	}
	.strength i.on {
		background: var(--text);
		border-color: var(--text);
	}
	.rules,
	.summary {
		list-style: none;
		padding: 0;
		display: grid;
		gap: 0.25rem;
	}
	.rules li {
		display: flex;
		gap: 0.5rem;
		align-items: center;
	}
	.rules .g {
		width: 1rem;
		text-align: center;
	}
	.rules .s {
		margin-left: auto;
		font-weight: 600;
	}
	.summary {
		gap: 0;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.summary li {
		display: grid;
		grid-template-columns: 6rem 1fr;
		gap: 0.625rem;
		padding: 0.625rem 0.875rem;
		border-top: 1px solid var(--line);
	}
	.summary li:first-child {
		border-top: 0;
	}
	.summary .st {
		font-weight: 700;
		display: inline-flex;
		gap: 0.375rem;
		align-items: center;
	}
	.summary small {
		display: block;
		color: var(--muted);
	}
	.enroll {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 1rem;
		align-items: start;
	}
	.howto {
		display: grid;
		gap: 0.5rem;
		padding-left: 1.25rem;
		margin: 0;
	}
	fieldset {
		border: 0;
		padding: 0;
		margin: 1rem 0 0;
	}
	.choice {
		display: flex;
		gap: 0.75rem;
		align-items: center;
		min-height: var(--target);
	}
	.choice input {
		width: 1.25rem;
		height: 1.25rem;
	}
	@media (max-width: 30rem) {
		.enroll {
			grid-template-columns: 1fr;
		}
	}
</style>
