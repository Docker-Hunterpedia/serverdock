<script lang="ts">
	// Settings > Security > Password and 2FA (mockup 02): the password, the authenticator and the recovery codes. Each change
	// is a dialog. The fields, the confirmation, the step-up, "Keep API tokens" and the leave guard of the recovery codes are
	// the same as before.
	import { getContext, tick } from 'svelte';
	import { guard as unsaved } from '../../../../../lib/flow.svelte';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import Qr from '../../../../../lib/Qr.svelte';
	import RecoveryCodes from '../../../../../lib/RecoveryCodes.svelte';
	import { ApiError, runAction, withStepUp, type Enrollment } from '../../../../../lib/api';
	import { copyText } from '../../../../../lib/copy';
	import { holdWhile } from '../../../../../lib/leave';
	import type { SecView } from '../../../../../lib/secview.svelte';

	const view = getContext<SecView>('sec');
	const info = $derived(view.info);

	// One in-dialog alert for whichever dialog is open.
	let dlgAlerts: Alerts | undefined = $state();
	let dlgError: string | null = $state(null);
	let dlgLinks: { id: string; text: string }[] = $state([]);
	let dlgStatus = $state('');
	async function dlgFail(msg: string, l: { id: string; text: string }[] = []) {
		dlgError = msg;
		dlgLinks = l;
		await tick();
		dlgAlerts?.focus();
	}
	function clearDlg() {
		dlgError = null;
		dlgLinks = [];
		dlgStatus = '';
	}

	/** A change is on its way: its form takes nothing more. */
	let sending = $state(false);

	// ---- password ------------------------------------------------------------------
	let pwDlg: Dialog | undefined = $state();
	let currentPassword = $state('');
	let newPassword = $state('');
	let keepTokensPw = $state(false);
	let pwErrors: Record<string, string> = $state({});

	async function changePassword(e: SubmitEvent) {
		e.preventDefault();
		view.begin();
		pwErrors = {};
		clearDlg();
		if (!currentPassword) pwErrors.current = 'Enter your current password.';
		if ([...newPassword].length < 12) pwErrors.next = 'The new password must have at least 12 characters.';
		else if (new TextEncoder().encode(newPassword).length > 256) pwErrors.next = 'The new password is longer than 256 bytes.';
		else if (info && newPassword.toLowerCase() === info.username.toLowerCase()) pwErrors.next = 'The new password must differ from the username.';
		if (Object.keys(pwErrors).length) return dlgFail('Fix the highlighted fields.', [...(pwErrors.current ? [{ id: 'current-password', text: 'Current password' }] : []), ...(pwErrors.next ? [{ id: 'new-password', text: 'New password' }] : [])]);
		const n = view.sessions.length;
		const active = view.activeTokens;
		const ok = await view.confirm!.ask({
			title: 'Change the password?',
			lines: [
				`All ${n} ${n === 1 ? 'session' : 'sessions'}, including this one, will be signed out.`,
				keepTokensPw ? `Your ${active} active API ${active === 1 ? 'token' : 'tokens'} will be kept.` : `Your ${active} active API ${active === 1 ? 'token' : 'tokens'} will be revoked.`
			],
			confirm: 'Change password and sign out'
		});
		if (!ok) return;
		sending = true;
		try {
			await withStepUp(() => runAction('auth.password_change', { current_password: currentPassword, new_password: newPassword, keep_tokens: keepTokensPw }));
			currentPassword = newPassword = '';
			await view.endSession('credentials');
		} catch (err) {
			currentPassword = '';
			if (err instanceof ApiError && err.code === 'wrong_password') {
				pwErrors = { current: 'That is not your current password.' };
				return dlgFail('That is not your current password.', [{ id: 'current-password', text: 'Current password' }]);
			}
			pwDlg?.close();
			await view.handle(err);
		} finally {
			sending = false;
		}
	}

	// ---- authenticator ----------------------------------------------------------------
	let totpDlg: Dialog | undefined = $state();
	let enrolling: Enrollment | undefined = $state();
	let reCode = $state('');
	let keepTokensTotp = $state(false);
	let reErrors: Record<string, string> = $state({});
	const grouped = $derived((enrolling?.secret ?? '').replace(/\s/g, '').replace(/(.{4})/g, '$1 ').trim());

	async function beginReenroll() {
		view.begin();
		try {
			enrolling = await withStepUp(() => runAction<Enrollment>('auth.totp_reenroll_begin'));
			reCode = '';
			reErrors = {};
			clearDlg();
			totpDlg?.open();
		} catch (e) {
			await view.handle(e);
		}
	}
	async function confirmReenroll(e: SubmitEvent) {
		e.preventDefault();
		if (!enrolling) return;
		view.begin();
		reErrors = {};
		clearDlg();
		const c = reCode.replace(/\s/g, '');
		if (!/^\d{6}$/.test(c)) {
			reErrors.code = 'Enter the 6 digits from your app.';
			return dlgFail('Enter the 6-digit code.', [{ id: 're-code', text: 'Code from the new authenticator' }]);
		}
		const n = view.sessions.length;
		const active = view.activeTokens;
		const ok = await view.confirm!.ask({
			title: 'Replace the authenticator?',
			lines: [
				'Codes from your old authenticator stop working.',
				`All ${n} ${n === 1 ? 'session' : 'sessions'}, including this one, will be signed out.`,
				keepTokensTotp ? `Your ${active} active API ${active === 1 ? 'token' : 'tokens'} will be kept.` : `Your ${active} active API ${active === 1 ? 'token' : 'tokens'} will be revoked.`
			],
			confirm: 'Replace authenticator and sign out'
		});
		if (!ok) return;
		sending = true;
		try {
			await withStepUp(() => runAction('auth.totp_reenroll_confirm', { enrollment_id: enrolling!.enrollment_id, code: c, keep_tokens: keepTokensTotp }));
			enrolling = undefined;
			await view.endSession('credentials');
		} catch (err) {
			reCode = '';
			if (err instanceof ApiError && (err.code === 'enrollment_expired' || err.code === 'enrollment_replaced')) {
				totpDlg?.close();
				return view.fail(`${err.message} Replace the authenticator again to get a new key.`);
			}
			if (err instanceof ApiError && (err.code === 'invalid_code' || err.code === 'code_reused')) {
				reErrors.code = err.code === 'code_reused' ? 'That code was already used. Wait for the next one.' : 'That code is wrong. Try the next code your app shows.';
				return dlgFail(reErrors.code, [{ id: 're-code', text: 'Code from the new authenticator' }]);
			}
			totpDlg?.close();
			await view.handle(err);
		} finally {
			sending = false;
		}
	}

	// ---- recovery codes -------------------------------------------------------------------
	let codesDlg: Dialog | undefined = $state();
	let newCodes: string[] = $state([]);
	let making = false;
	holdWhile(
		() => making,
		() => (view.status = 'Wait for the new recovery codes: they are shown once.')
	);
	async function regenerate() {
		view.begin();
		const left = info?.recovery_codes_left ?? 0;
		const ok = await view.confirm!.ask({
			title: 'Make new recovery codes?',
			lines: [`Your ${left} unused ${left === 1 ? 'code' : 'codes'} will stop working. The new ones are shown once.`],
			confirm: 'Make new codes'
		});
		if (!ok) return;
		making = true;
		try {
			const r = await withStepUp(() => runAction<{ codes: string[] }>('auth.recovery_regenerate'));
			making = false;
			newCodes = r.codes;
			if (view.info) view.info.recovery_codes_left = r.codes.length;
			clearDlg();
			codesDlg?.open();
		} catch (e) {
			making = false;
			await view.handle(e);
		}
	}
	/** Escape does not close the codes: say why, and say it again on a second try (clear first so the region re-reads). */
	async function refused() {
		dlgStatus = '';
		await tick();
		dlgStatus = unsaved.unsavedCodes ? 'Tick "I have saved these codes" before you close. They are not shown again.' : 'Use Continue to close this dialog.';
	}
</script>

<section aria-labelledby="password-heading">
	<h2 id="password-heading" tabindex="-1">Password</h2>
	<p>Change the password you sign in with. All sessions are signed out afterwards.</p>
	<div class="actions"><button type="button" onclick={() => (view.begin(), clearDlg(), pwDlg?.open())}>Change password…</button></div>
</section>

<section aria-labelledby="totp-heading">
	<h2 id="totp-heading" tabindex="-1">Authenticator</h2>
	<p>Replace the app that makes your sign-in codes, for example after changing phones.</p>
	<div class="actions"><button type="button" id="reenroll-button" onclick={beginReenroll}>Replace authenticator…</button></div>
</section>

<section aria-labelledby="codes-heading">
	<h2 id="codes-heading" tabindex="-1">Recovery codes</h2>
	<p id="codes-left">You have {info?.recovery_codes_left ?? 0} unused recovery {info?.recovery_codes_left === 1 ? 'code' : 'codes'}.</p>
	<div class="actions"><button type="button" onclick={regenerate}>Make new recovery codes…</button></div>
</section>

<Dialog bind:this={pwDlg} title="Change the password" onclose={() => ((currentPassword = newPassword = ''), (keepTokensPw = false), (pwErrors = {}), clearDlg())}>
	<Alerts error={dlgError} links={dlgLinks} bind:this={dlgAlerts} />
	<form onsubmit={changePassword} novalidate data-hold={sending}>
		<!-- For password managers: which account this password belongs to. -->
		<input class="sr" type="text" name="username" autocomplete="username" value={info?.username ?? ''} readonly tabindex="-1" aria-hidden="true" />
		<Field id="current-password" label="Current password" bind:value={currentPassword} type="password" autocomplete="current-password" error={pwErrors.current} />
		<Field id="new-password" label="New password" bind:value={newPassword} type="password" autocomplete="new-password" hint="At least 12 characters. A few ordinary words work well." error={pwErrors.next} />
		<p class="check-row">
			<label class="check"><input type="checkbox" bind:checked={keepTokensPw} aria-describedby="keep-pw-hint" /> Keep API tokens</label>
		</p>
		<p id="keep-pw-hint" class="hint">Tick this only if you are rotating routinely, not after a suspected compromise.</p>
		<div class="actions">
			<button type="submit" class="primary">Change password…</button>
			<button type="button" onclick={() => pwDlg?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={totpDlg} title="Replace the authenticator" headingFirst onclose={() => ((enrolling = undefined), (reCode = ''), (keepTokensTotp = false), (reErrors = {}), clearDlg())}>
	<Alerts error={dlgError} links={dlgLinks} status={dlgStatus} bind:this={dlgAlerts} />
	{#if enrolling}
		<form onsubmit={confirmReenroll} novalidate data-hold={sending}>
			<h3 id="reenroll-heading">Add the new key</h3>
			<p id="re-key-label" class="hint">New setup key</p>
			<div class="codeblock" role="group" aria-labelledby="re-key-label">
				<code id="re-key">{grouped}</code>
				<button type="button" onclick={async () => (dlgStatus = (await copyText(enrolling!.secret)) ? 'Key copied.' : 'Could not copy.')}>Copy key</button>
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
				<button type="submit" class="primary">Replace authenticator…</button>
				<button type="button" onclick={() => totpDlg?.close()}>Cancel</button>
			</div>
		</form>
	{/if}
</Dialog>

<Dialog bind:this={codesDlg} title="Your new recovery codes" dismissable={false} describedby="codes-lead" onrefuse={refused} onclose={() => (newCodes = [])}>
	<Alerts status={dlgStatus} />
	{#if newCodes.length}
		<RecoveryCodes
			codes={newCodes}
			lead="Your old codes no longer work. Each of these signs you in once. Keep them somewhere safe and private. They are shown only now."
			onstatus={(m) => (dlgStatus = m)}
			onfinish={() => {
				codesDlg?.close();
				view.status = 'New recovery codes saved.';
				void tick().then(() => document.getElementById('codes-heading')?.focus());
			}}
		/>
	{/if}
</Dialog>

<style>
	h2:focus {
		outline: none;
	}
	h3 {
		margin: 1rem 0 0.5rem;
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
