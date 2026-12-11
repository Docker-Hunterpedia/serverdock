<script lang="ts">
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import Mark from '../../../../lib/Mark.svelte';
	import type { Mark as MarkInfo } from '../../../../lib/mark';
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import {
		ApiError,
		Cancelled,
		NETWORK_MESSAGE,
		runAction,
		setAuditHandler,
		setStepUpHandler,
		signedOutReason,
		withStepUp,
		type Enrollment,
		type PanelCert,
		type SessionInfo,
		type SessionRow,
		type TokenCreated,
		type TokenRow
	} from '../../../../lib/api';
	import { copyText } from '../../../../lib/copy';
	import { flash } from '../../../../lib/flow.svelte';
	import { absolute, daysUntil } from '../../../../lib/time';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import Qr from '../../../../lib/Qr.svelte';
	import RecoveryCodes from '../../../../lib/RecoveryCodes.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import PasskeysSection from '../../../../lib/PasskeysSection.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { panelStatus, type PanelStatus } from '../../../../lib/domains';
	import { MCP_DOCS_URL } from '../../../../lib/services';
	import { clockText } from '../../../../lib/overview';

	let info: SessionInfo | undefined = $state();
	let sessions: SessionRow[] = $state([]);
	let tokens: TokenRow[] = $state([]);
	let cert: PanelCert | undefined = $state();
	let loaded = $state(false);
	// The re-secure checklist (plan 0006 D14): from panel.status, a courtesy that may fail without the page failing.
	let panel: PanelStatus | undefined = $state();
	const checklist = $derived(panel?.checklist && panel.checklist.pending ? panel.checklist : undefined);
	const onChecklistDomain = $derived(!!checklist && location.hostname === checklist.domain);
	const TARGETS: Record<string, string> = { 'auth.totp_reenroll_begin': 'totp-heading', 'auth.password_change': 'password-heading', 'auth.recovery_regenerate': 'codes-heading' };

	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	// An action that went through but whose audit record was not written is a warning, never plain success.
	let unrecorded = false;
	let status = $state('');
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepUpVerb = 'Confirm';

	// ---- loading ---------------------------------------------------------------
	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	/** Maps any action error to the page's one alert; true when it was handled. */
	async function handle(e: unknown): Promise<void> {
		if (e instanceof Cancelled) return;
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (e.code === 'network') return fail(NETWORK_MESSAGE);
		return fail(e.message);
	}
	async function load() {
		try {
			[info, { sessions }, { tokens }, cert] = await Promise.all([
				runAction<SessionInfo>('auth.session_info'),
				runAction<{ sessions: SessionRow[] }>('auth.sessions_list'),
				runAction<{ tokens: TokenRow[] }>('tokens.list'),
				runAction<PanelCert>('system.panel_cert')
			]);
			loaded = true;
			panel = await panelStatus().catch(() => undefined);
		} catch (e) {
			await handle(e);
		}
	}
	const AUDIT_WARNING = 'The change went through, but its audit record could not be written. Check the server disk and logs.';
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('', stepUpVerb));
		setAuditHandler(() => {
			unrecorded = true;
			void fail(AUDIT_WARNING);
		});
		void load();
	});
	onDestroy(() => {
		setStepUpHandler(undefined);
		setAuditHandler(undefined);
	});
	/** Starting an action clears the previous message. The shown-once token stays until the user hides it or leaves: on a phone, switching apps to paste it must not destroy it. */
	function begin() {
		error = null;
		links = [];
		unrecorded = false;
	}
	/** Where an action that ends the session carries its audit warning. */
	function endSession(reason: string) {
		if (unrecorded) flash.audit = 'unrecorded';
		return goto(`/signed-out?reason=${reason}`);
	}

	const others = $derived(sessions.filter((s) => !s.current));
	const certDays = $derived(cert ? daysUntil(cert.not_after) : 0);
	const certWarn = $derived(!!cert && certDays < 60);
	const activeTokens = $derived(tokens.filter((t) => !t.revoked && new Date(t.expires_at).getTime() > Date.now()).length);

	function tokenState(t: TokenRow): MarkInfo {
		if (t.revoked) return { symbol: '◌', word: 'Revoked' };
		if (new Date(t.expires_at).getTime() <= Date.now()) return { icon: 'warn', word: 'Expired' };
		return { symbol: '●', word: 'Active' };
	}

	function focusAfterRemoval(table: string, index: number) {
		return tick().then(() => {
			const buttons = [...document.querySelectorAll<HTMLElement>(`[data-table="${table}"] .row-action`)].filter((b) => b.offsetParent !== null);
			(buttons[index] ?? buttons[buttons.length - 1] ?? document.getElementById(`${table}-heading`))?.focus();
		});
	}

	// ---- sessions ---------------------------------------------------------------
	/** "Chrome on macOS" from a browser's user agent; anything else (curl/8.7.1) as it is. The full text is the cell's title. */
	function deviceName(ua: string): string {
		const b = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : '';
		const os = /iPhone|iPad|Android|Windows|Mac OS X|Linux/.exec(ua)?.[0];
		return b ? b + (os ? ` on ${os === 'Mac OS X' ? 'macOS' : os}` : '') : ua || 'Unknown device';
	}
	async function revokeSession(s: SessionRow, index: number) {
		begin();
		const device = s.user_agent ? deviceName(s.user_agent) : 'an unknown device';
		const ok = await confirm!.ask(
			s.current
				? { title: 'Sign out this device?', lines: [`This is the session you are using (${device}, ${s.ip_key}). You will be signed out and taken to the sign-in page.`], confirm: 'Sign out this device' }
				: { title: 'Sign out this session?', lines: [`${device}, ${s.ip_key}, last active ${absolute(s.last_seen_at)}. It stops working at once.`], confirm: 'Sign out this session' }
		);
		if (!ok) return;
		try {
			await withStepUp(() => runAction('auth.sessions_revoke', { public_id: s.public_id }));
			if (s.current) return void (await endSession('signed_out'));
			sessions = sessions.filter((x) => x.public_id !== s.public_id);
			status = 'Session signed out.';
			if (!unrecorded) await focusAfterRemoval('sessions', index); // a warning alert keeps focus
		} catch (e) {
			await handle(e);
		}
	}
	async function revokeOthers() {
		begin();
		const n = others.length;
		if (n === 0) {
			status = 'There are no other sessions to sign out.';
			return;
		}
		const ok = await confirm!.ask({
			title: 'Sign out everywhere else?',
			lines: [`${n} other ${n === 1 ? 'session' : 'sessions'} will be signed out. This device stays signed in.`],
			confirm: `Sign out ${n} ${n === 1 ? 'session' : 'sessions'}`
		});
		if (!ok) return;
		try {
			await withStepUp(() => runAction('auth.sessions_revoke', { all_others: true }));
			sessions = sessions.filter((x) => x.current);
			status = `${n} ${n === 1 ? 'session' : 'sessions'} signed out.`;
			await tick();
			if (!unrecorded) document.getElementById('sessions-heading')?.focus();
		} catch (e) {
			await handle(e);
		}
	}

	// ---- API tokens --------------------------------------------------------------
	let tokenName = $state('');
	let tokenScope = $state('read');
	let tokenDays = $state('90');
	let tokenErrors: Record<string, string> = $state({});
	let created: TokenCreated | undefined = $state();
	let busyToken = $state(false);

	async function createToken(e: SubmitEvent) {
		e.preventDefault();
		if (busyToken) return;
		begin();
		tokenErrors = {};
		const days = Number(tokenDays);
		if (!tokenName.trim()) tokenErrors.name = 'Say what the token is for.';
		if (!Number.isInteger(days) || days < 1 || days > 365) tokenErrors.days = 'Enter a whole number of days from 1 to 365.';
		if (Object.keys(tokenErrors).length) return fail('Fix the highlighted fields.', [...(tokenErrors.name ? [{ id: 'token-name', text: 'Name' }] : []), ...(tokenErrors.days ? [{ id: 'token-days', text: 'Expires in (days)' }] : [])]);
		busyToken = true;
		status = 'Creating the token…';
		try {
			created = await withStepUp(() => runAction<TokenCreated>('tokens.create', { name: tokenName.trim(), scope: tokenScope, expires_in_days: days }));
			tokenName = '';
			status = 'Token created. It is shown once.';
			tokens = (await runAction<{ tokens: TokenRow[] }>('tokens.list')).tokens;
			await tick();
			document.getElementById('new-token-heading')?.focus();
		} catch (err) {
			status = '';
			await handle(err);
		} finally {
			busyToken = false;
		}
	}
	async function revokeToken(t: TokenRow, index: number) {
		begin();
		const ok = await confirm!.ask({
			title: 'Revoke this token?',
			lines: [`"${t.name}" (sd_${t.prefix}…, ${t.scope}). Anything using it stops working at once. This cannot be undone.`],
			confirm: 'Revoke token'
		});
		if (!ok) return;
		try {
			await withStepUp(() => runAction('tokens.revoke', { id: t.id }));
			tokens = tokens.map((x) => (x.id === t.id ? { ...x, revoked: true } : x));
			status = `Token "${t.name}" revoked.`;
			if (!unrecorded) await focusAfterRemoval('tokens', index);
		} catch (e) {
			await handle(e);
		}
	}
	async function dismissChecklist() {
		const ok = await confirm?.ask({
			title: 'Dismiss the checklist?',
			lines: ['This hides the steps without doing them. Your authenticator, password and recovery codes stay as they are, and they were set up over a connection someone on your network could have watched. ServerDock records that you dismissed it.'],
			confirm: 'Dismiss the checklist'
		});
		if (!ok) return;
		begin();
		try {
			stepUpVerb = 'Dismiss the checklist';
			await withStepUp(() => runAction('auth.totp_reenrol_dismiss'));
			stepUpVerb = 'Confirm';
			panel = await panelStatus().catch(() => undefined);
			status = 'The checklist was dismissed.';
			await tick();
			document.getElementById('panel-heading')?.focus();
		} catch (e) {
			await handle(e);
		}
	}
	function goTo(e: MouseEvent, id: string) {
		e.preventDefault();
		document.getElementById(id)?.scrollIntoView();
		document.getElementById(id)?.focus();
	}
	async function hideToken() {
		created = undefined;
		await tick();
		document.getElementById('tokens-heading')?.focus(); // the button is gone: focus goes to the section
	}
	async function copyToken() {
		status = created && (await copyText(created.token)) ? 'Token copied.' : 'Could not copy. Select the token and copy it yourself.';
	}

	// ---- password ------------------------------------------------------------------
	let currentPassword = $state('');
	let newPassword = $state('');
	let keepTokensPw = $state(false);
	let pwErrors: Record<string, string> = $state({});

	async function changePassword(e: SubmitEvent) {
		e.preventDefault();
		begin();
		pwErrors = {};
		if (!currentPassword) pwErrors.current = 'Enter your current password.';
		if ([...newPassword].length < 12) pwErrors.next = 'The new password must have at least 12 characters.';
		else if (new TextEncoder().encode(newPassword).length > 256) pwErrors.next = 'The new password is longer than 256 bytes.';
		else if (info && newPassword.toLowerCase() === info.username.toLowerCase()) pwErrors.next = 'The new password must differ from the username.';
		if (Object.keys(pwErrors).length) return fail('Fix the highlighted fields.', [...(pwErrors.current ? [{ id: 'current-password', text: 'Current password' }] : []), ...(pwErrors.next ? [{ id: 'new-password', text: 'New password' }] : [])]);
		const n = sessions.length;
		const ok = await confirm!.ask({
			title: 'Change the password?',
			lines: [
				`All ${n} ${n === 1 ? 'session' : 'sessions'}, including this one, will be signed out.`,
				keepTokensPw ? `Your ${activeTokens} active API ${activeTokens === 1 ? 'token' : 'tokens'} will be kept.` : `Your ${activeTokens} active API ${activeTokens === 1 ? 'token' : 'tokens'} will be revoked.`
			],
			confirm: 'Change password and sign out'
		});
		if (!ok) return;
		try {
			await withStepUp(() => runAction('auth.password_change', { current_password: currentPassword, new_password: newPassword, keep_tokens: keepTokensPw }));
			currentPassword = newPassword = '';
			await endSession('credentials');
		} catch (err) {
			currentPassword = '';
			if (err instanceof ApiError && err.code === 'wrong_password') {
				pwErrors = { current: 'That is not your current password.' };
				return fail('That is not your current password.', [{ id: 'current-password', text: 'Current password' }]);
			}
			await handle(err);
		}
	}

	// ---- authenticator ----------------------------------------------------------------
	let enrolling: Enrollment | undefined = $state();
	let reCode = $state('');
	let keepTokensTotp = $state(false);
	let reErrors: Record<string, string> = $state({});
	const grouped = $derived((enrolling?.secret ?? '').replace(/\s/g, '').replace(/(.{4})/g, '$1 ').trim());

	async function beginReenroll() {
		begin();
		try {
			enrolling = await withStepUp(() => runAction<Enrollment>('auth.totp_reenroll_begin'));
			reCode = '';
			reErrors = {};
			status = 'Add the new key to your authenticator app, then enter a code from it.';
			await tick();
			document.getElementById('reenroll-heading')?.focus();
		} catch (e) {
			await handle(e);
		}
	}
	async function cancelReenroll() {
		enrolling = undefined;
		status = '';
		await tick();
		document.getElementById('reenroll-button')?.focus();
	}
	async function confirmReenroll(e: SubmitEvent) {
		e.preventDefault();
		if (!enrolling) return;
		begin();
		reErrors = {};
		const c = reCode.replace(/\s/g, '');
		if (!/^\d{6}$/.test(c)) {
			reErrors.code = 'Enter the 6 digits from your app.';
			return fail('Enter the 6-digit code.', [{ id: 're-code', text: 'Code from the new authenticator' }]);
		}
		const n = sessions.length;
		const ok = await confirm!.ask({
			title: 'Replace the authenticator?',
			lines: [
				'Codes from your old authenticator stop working.',
				`All ${n} ${n === 1 ? 'session' : 'sessions'}, including this one, will be signed out.`,
				keepTokensTotp ? `Your ${activeTokens} active API ${activeTokens === 1 ? 'token' : 'tokens'} will be kept.` : `Your ${activeTokens} active API ${activeTokens === 1 ? 'token' : 'tokens'} will be revoked.`
			],
			confirm: 'Replace authenticator and sign out'
		});
		if (!ok) return;
		try {
			await withStepUp(() => runAction('auth.totp_reenroll_confirm', { enrollment_id: enrolling!.enrollment_id, code: c, keep_tokens: keepTokensTotp }));
			enrolling = undefined;
			await endSession('credentials');
		} catch (err) {
			reCode = '';
			if (err instanceof ApiError && (err.code === 'enrollment_expired' || err.code === 'enrollment_replaced')) {
				enrolling = undefined;
				return fail(`${err.message} Replace the authenticator again to get a new key.`);
			}
			if (err instanceof ApiError && (err.code === 'invalid_code' || err.code === 'code_reused')) {
				reErrors.code = err.code === 'code_reused' ? 'That code was already used. Wait for the next one.' : 'That code is wrong. Try the next code your app shows.';
				return fail(reErrors.code, [{ id: 're-code', text: 'Code from the new authenticator' }]);
			}
			await handle(err);
		}
	}

	// ---- recovery codes -------------------------------------------------------------------
	let newCodes: string[] = $state([]);
	async function regenerate() {
		begin();
		const left = info?.recovery_codes_left ?? 0;
		const ok = await confirm!.ask({
			title: 'Make new recovery codes?',
			lines: [`Your ${left} unused ${left === 1 ? 'code' : 'codes'} will stop working. The new ones are shown once.`],
			confirm: 'Make new codes'
		});
		if (!ok) return;
		try {
			const r = await withStepUp(() => runAction<{ codes: string[] }>('auth.recovery_regenerate'));
			newCodes = r.codes;
			if (info) info.recovery_codes_left = r.codes.length;
			await tick();
			document.getElementById('codes-heading')?.focus();
		} catch (e) {
			await handle(e);
		}
	}
</script>

<svelte:head>
	<title>Security · ServerDock</title>
</svelte:head>

<PageHeading>Security</PageHeading>

<Alerts bind:this={alerts} {error} {links} {status} />

<!-- Always in the page, filled once the certificate is known, so the warning is announced. -->
<div role="status" class="cert-status">
	{#if loaded && cert && certWarn}
		<p class="warn">
			<StatusIcon name="warn" />
			The panel certificate {certDays < 0 ? 'has expired' : `expires in ${certDays} ${certDays === 1 ? 'day' : 'days'}`} ({absolute(cert.not_after)}). ServerDock renews it when it starts: restart ServerDock soon.
		</p>
	{/if}
</div>

{#if !loaded && !error}
	<p>Loading…</p>
{/if}

{#if loaded && checklist}
	<section aria-labelledby="checklist-h" data-testid="checklist">
		<h2 id="checklist-h" tabindex="-1">Make your sign-in safe again</h2>
		<p>Your sign-in was set up over a self-signed connection, which someone on the network could have watched. {onChecklistDomain ? `At https://${checklist.domain}:` : `You are on ${location.host}. Each link opens https://${checklist.domain} in this tab, where you sign in again and do the step there.`}</p>
		<ul class="checklist">
			{#each checklist.items ?? [] as it (it.action)}
				{@const target = TARGETS[it.action] ?? 'panel-heading'}
				<li>
					{#if onChecklistDomain}
						<a href="#{target}" onclick={(e) => goTo(e, target)}>{it.label}</a>
					{:else}
						<a href="https://{checklist.domain}/settings/security#{target}">{it.label} at {checklist.domain}</a>
					{/if}
				</li>
			{/each}
		</ul>
		<div class="actions"><button type="button" onclick={dismissChecklist}>Dismiss this checklist</button></div>
	</section>
{/if}

{#if loaded && info && cert}
	<section aria-labelledby="panel-heading">
		<h2 id="panel-heading" tabindex="-1">This server</h2>
		<dl class="srows">
			<div><dt>Panel certificate fingerprint (SHA-256)</dt><dd><code id="fingerprint">{cert.fingerprint}</code></dd></div>
			<div><dt>Certificate created</dt><dd>{absolute(cert.created)}</dd></div>
			<div><dt>Certificate expires</dt><dd>{absolute(cert.not_after)}</dd></div>
			<div>
				<dt>Admin created</dt>
				<dd id="admin-created">{info.admin_created_from || info.admin_created_at ? `Admin created from ${info.admin_created_from || 'an unknown address'} at ${absolute(info.admin_created_at)}` : 'Not recorded'}</dd>
			</div>
		</dl>
	</section>

	<section aria-labelledby="sessions-heading" data-table="sessions">
		<h2 id="sessions-heading" tabindex="-1">Sessions</h2>
		<ResponsiveTable
			caption="Signed-in sessions"
			hideCaption
			columns={[
				{ key: 'device', label: 'Device' },
				{ key: 'ip', label: 'Address' },
				{ key: 'since', label: 'Signed in' },
				{ key: 'seen', label: 'Last active' },
				{ key: 'state', label: 'State' },
				{ key: 'action', label: 'Action' }
			]}
			rows={sessions}
			rowKey={(s) => s.public_id}
			rowLabel={(s) => s.user_agent}
			empty="No sessions."
		>
			{#snippet cell(s, key)}
				{#if key === 'device'}<span title={s.user_agent}>{deviceName(s.user_agent)}</span>
				{:else if key === 'ip'}{s.ip_key}
				{:else if key === 'since'}<time class="nw" datetime={s.created_at} title={absolute(s.created_at)}>{clockText(s.created_at)}</time>
				{:else if key === 'seen'}<time class="nw" datetime={s.last_seen_at} title={absolute(s.last_seen_at)}>{clockText(s.last_seen_at)}</time>
				{:else if key === 'state'}<span aria-hidden="true">●</span> {s.current ? 'This device' : 'Active'}
				{:else}
					<button type="button" class="row-action" onclick={() => revokeSession(s, sessions.indexOf(s))}>
						{#if s.current}Sign out this device{:else}Sign out<span class="sr"> session from {s.ip_key}, {deviceName(s.user_agent)}</span>{/if}
					</button>
				{/if}
			{/snippet}
		</ResponsiveTable>
		<p>
			<button type="button" onclick={revokeOthers} aria-disabled={others.length === 0} class="others">
				Sign out everywhere else ({others.length} other {others.length === 1 ? 'session' : 'sessions'})
			</button>
		</p>
	</section>

	<section aria-labelledby="tokens-heading" data-table="tokens">
		<h2 id="tokens-heading" tabindex="-1">API tokens</h2>
		<p class="hint">A token lets a script or an AI client call ServerDock without your password. It can never change credentials or run destructive actions.</p>
		<p class="hint">For an AI client, create a Read token and use the read-only MCP endpoint at <code>/mcp</code>. <a href={MCP_DOCS_URL} target="_blank" rel="noopener noreferrer">How to connect an AI client (opens GitHub)</a></p>
		<ResponsiveTable
			caption="API tokens"
			hideCaption
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'prefix', label: 'Prefix' },
				{ key: 'scope', label: 'Scope' },
				{ key: 'expires', label: 'Expires' },
				{ key: 'used', label: 'Last used' },
				{ key: 'state', label: 'State' },
				{ key: 'action', label: 'Action' }
			]}
			rows={tokens}
			rowKey={(t) => t.id}
			rowLabel={(t) => t.name}
			empty="No API tokens yet."
		>
			{#snippet cell(t, key)}
				{#if key === 'name'}{t.name}
				{:else if key === 'prefix'}<code>sd_{t.prefix}…</code>
				{:else if key === 'scope'}{t.scope}
				{:else if key === 'expires'}{absolute(t.expires_at)}
				{:else if key === 'used'}{absolute(t.last_used_at)}
				{:else if key === 'state'}<Mark symbol={tokenState(t).symbol} icon={tokenState(t).icon} /> {tokenState(t).word}
				{:else if !t.revoked}
					<button type="button" class="row-action" onclick={() => revokeToken(t, tokens.indexOf(t))}>Revoke<span class="sr"> token {t.name} (sd_{t.prefix}…)</span></button>
				{:else}<span class="muted">None</span>
				{/if}
			{/snippet}
		</ResponsiveTable>

		{#if created}
			<div class="banner" role="group" aria-labelledby="new-token-heading">
				<h3 id="new-token-heading" tabindex="-1">Your new token</h3>
				<p>Copy it now. It is shown only once and cannot be looked up later.</p>
				<div class="codeblock"><code id="new-token">{created.token}</code><button type="button" onclick={copyToken}>Copy token</button></div>
				<p class="hint">{created.scope} scope, expires {absolute(created.expires_at)}.</p>
				<button type="button" onclick={hideToken}>I have copied it, hide it</button>
			</div>
		{/if}

		<form onsubmit={createToken} aria-busy={busyToken} novalidate>
			<h3>Create a token</h3>
			<Field id="token-name" label="Name" bind:value={tokenName} autocomplete="off" hint="What it is for, for example “backup script”." error={tokenErrors.name} />
			<div class="field">
				<label for="token-scope">Scope</label>
				<p id="token-scope-hint" class="hint">Read can only look; write can change non-sensitive things; admin can do everything an API token may.</p>
				<select id="token-scope" bind:value={tokenScope} aria-describedby="token-scope-hint">
					<option value="read">Read</option>
					<option value="write">Write</option>
					<option value="admin">Admin</option>
				</select>
			</div>
			<Field id="token-days" label="Expires in (days)" bind:value={tokenDays} inputmode="numeric" hint="1 to 365. 90 is a good default." error={tokenErrors.days} />
			<div class="actions"><button type="submit" class="primary" aria-disabled={busyToken}>Create token</button></div>
		</form>
	</section>

	<PasskeysSection onstatus={(m) => (status = m)} onerror={(e) => (begin(), handle(e))} />

	<section aria-labelledby="password-heading">
		<h2 id="password-heading" tabindex="-1">Password</h2>
		<form onsubmit={changePassword} novalidate>
			<!-- For password managers: which account this password belongs to. -->
			<input class="sr" type="text" name="username" autocomplete="username" value={info.username} readonly tabindex="-1" aria-hidden="true" />
			<Field id="current-password" label="Current password" bind:value={currentPassword} type="password" autocomplete="current-password" error={pwErrors.current} />
			<Field id="new-password" label="New password" bind:value={newPassword} type="password" autocomplete="new-password" hint="At least 12 characters. A few ordinary words work well." error={pwErrors.next} />
			<p class="check-row">
				<label class="check"><input type="checkbox" bind:checked={keepTokensPw} aria-describedby="keep-pw-hint" /> Keep API tokens</label>
			</p>
			<p id="keep-pw-hint" class="hint">Tick this only if you are rotating routinely, not after a suspected compromise.</p>
			<div class="actions"><button type="submit" class="primary">Change password…</button></div>
		</form>
	</section>

	<section aria-labelledby="totp-heading">
		<h2 id="totp-heading" tabindex="-1">Authenticator</h2>
		{#if !enrolling}
			<p>Replace the app that makes your sign-in codes, for example after changing phones.</p>
			<div class="actions"><button type="button" id="reenroll-button" onclick={beginReenroll}>Replace authenticator…</button></div>
		{:else}
			<form onsubmit={confirmReenroll} novalidate>
				<h3 id="reenroll-heading" tabindex="-1">Add the new key</h3>
				<p id="re-key-label" class="hint">New setup key</p>
				<div class="codeblock" role="group" aria-labelledby="re-key-label">
					<code id="re-key">{grouped}</code>
					<button type="button" onclick={async () => (status = (await copyText(enrolling!.secret)) ? 'Key copied.' : 'Could not copy.')}>Copy key</button>
				</div>
				<p class="hint">Clipboard history apps may keep a copy of what you copy here. Typing the key into your app is safer.</p>
				<Qr text={enrolling.otpauth_uri} label="QR code for your authenticator app" />
				<p><a href={enrolling.otpauth_uri}>Open in authenticator app on this device</a></p>
				<Field id="re-code" label="Code from the new authenticator" bind:value={reCode} inputmode="numeric" autocomplete="one-time-code" maxlength={7} error={reErrors.code} />
				<p class="check-row">
					<label class="check"><input type="checkbox" bind:checked={keepTokensTotp} aria-describedby="keep-totp-hint" /> Keep API tokens</label>
				</p>
				<p id="keep-totp-hint" class="hint">Tick this only if you are rotating routinely, not after a suspected compromise.</p>
				<div class="actions">
					<button type="button" onclick={cancelReenroll}>Cancel</button>
					<button type="submit" class="primary">Replace authenticator…</button>
				</div>
			</form>
		{/if}
	</section>

	<section aria-labelledby="codes-heading">
		<h2 id="codes-heading" tabindex="-1">Recovery codes</h2>
		{#if newCodes.length}
			<RecoveryCodes
				codes={newCodes}
				lead="Your old codes no longer work. Each of these signs you in once. Keep them somewhere safe and private. They are shown only now."
				onstatus={(m) => (status = m)}
				onfinish={() => {
					newCodes = [];
					status = 'New recovery codes saved.';
					void tick().then(() => document.getElementById('codes-heading')?.focus());
				}}
			/>
		{:else}
			<p id="codes-left">You have {info.recovery_codes_left} unused recovery {info.recovery_codes_left === 1 ? 'code' : 'codes'}.</p>
			<div class="actions"><button type="button" onclick={regenerate}>Make new recovery codes…</button></div>
		{/if}
	</section>
{/if}

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />

<style>
	h3 {
		margin: 1rem 0 0.5rem;
	}
	h2:focus,
	h3:focus {
		outline: none;
	}
	.checklist li {
		margin: 0 0 0.25rem;
	}
	.checklist a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.warn {
		border: 2px solid var(--text);
		border-radius: 0.75rem;
		padding: 0.75rem 1rem;
		margin: 0 0 1.125rem;
		background: var(--surface);
	}
	.muted {
		color: var(--muted);
	}
	select {
		display: block;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
	}
	.check {
		display: inline-flex;
		align-items: center;
		gap: 0.75rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.check input {
		width: 1.5rem;
		height: 1.5rem;
	}
	.check-row {
		margin: 0.5rem 0 0;
	}
</style>
