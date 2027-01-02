<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	// Settings > People (plan 0039): who can sign in, the open invitations, and what an administrator does with them. The
	// invitation link is shown once, in its dialog, and is gone with it.
	import { beforeNavigate, goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import FormDialog from '../../../../lib/FormDialog.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, NETWORK_MESSAGE, UNREACHABLE, giveUpAfter, runAction, unknownOutcome, setAuditHandler, setStepUpHandler, signedOutReason, withStepUp, actionCall, type ActionInput, type ActionName } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import { copyText } from '../../../../lib/copy';
	import { me } from '../../../../lib/me.svelte';
	import { absolute } from '../../../../lib/time';

	type Members = components['schemas']['MembersListOutput'];
	type Person = Members['people'][number];
	type Invite = Members['invitations'][number];
	type Made = components['schemas']['MembersInviteOutput'];

	let data: Members | undefined = $state();
	let loadFailed = $state(false);
	/** The list could not be read again: it may not show what is so now. */
	let stale = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	let busy = $state(false);
	let unrecorded = false;
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let stepVerb = 'Confirm';

	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let name = $state('');
	let nameError = $state('');
	let dlgError: string | null = $state(null);
	let dlgStatus = $state('');
	let made: Made | undefined = $state();

	const plural = (n: number, one: string) => `${n} ${n === 1 ? one : `${one}s`}`;
	const roleWord = (r: string) => (r === 'admin' ? 'Administrator' : 'Member');
	const WARNING = 'The change went through, but its audit record could not be written. Check the server disk and logs.';

	/** False when the list could not be read; `quiet` leaves saying so to the caller. */
	async function load(quiet = false): Promise<boolean> {
		try {
			data = await runAction<Members>('members.list');
			loadFailed = stale = false;
			return true;
		} catch (e) {
			loadFailed = !data;
			stale = !!data;
			if (!quiet) await fail(e, UNREACHABLE);
			return false;
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepWhy, stepVerb));
		setAuditHandler(() => (unrecorded = true));
		void load();
	});
	onDestroy(() => {
		setStepUpHandler(undefined);
		setAuditHandler(undefined);
		made = undefined;
	});
	beforeNavigate((nav) => {
		// Back would close the dialog and lose a link that cannot be shown again.
		if (nav.type === 'popstate' && (made || (busy && dlg?.opened()))) {
			nav.cancel();
			return void refused();
		}
		confirmDialog?.close();
		formDialog?.close();
		dlg?.close();
	});

	async function fail(e: unknown, unreachable = NETWORK_MESSAGE) {
		if (e instanceof Cancelled) return said('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		status = '';
		error = e.code === 'network' ? unreachable : e.message;
		await tick();
		alerts?.focus();
	}
	/** Says the result where the keyboard goes, so that it is read and in view. */
	async function said(message: string) {
		error = unrecorded ? WARNING : null;
		status = '';
		await tick();
		status = message;
		await tick();
		if (unrecorded) alerts?.focus();
		else alerts?.focusStatus();
	}

	/** One change to a person or an invitation, then the list again. */
	async function change<N extends ActionName>(action: N, input: ActionInput<N>, done: string, confirm?: string) {
		if (busy) return;
		busy = true;
		error = null;
		unrecorded = false;
		status = 'Sending…';
		try {
			await withStepUp(() => runAction(...actionCall(action, input, undefined, confirm)));
			const read = await load(true);
			await said(read ? done : `${done} The list could not be read again.`);
		} catch (e) {
			// A lost answer: show what is so now, if the server can be reached.
			if (e instanceof ApiError && e.code === 'network') await load(true);
			await fail(e);
		} finally {
			busy = false;
		}
	}

	// The dialogs are short, so that their title and first sentence are in view on a small phone.
	const SIGNED_OUT = 'Their sessions, tokens and queued jobs end. Running jobs finish, but a build that is running will not deploy.';
	const KNOWN = 'Webhooks, secrets and open enrolment tokens they know still work: change the ones that matter.';
	const updates = (p: Person) => (p.auto_updates ? [`${plural(p.auto_updates, 'automatic update')} they approved ${p.auto_updates === 1 ? 'stops' : 'stop'}.`] : []);

	/** An earlier result is not left standing under the next question. */
	const quiet = () => ((status = ''), (error = null));

	async function setRole(p: Person) {
		quiet();
		const up = p.role !== 'admin';
		const ok = await confirmDialog?.ask({
			title: up ? `Make ${p.username} an administrator?` : `Make ${p.username} a member?`,
			lines: up
				? ['They can then do everything you can: secrets, settings, apps and people, you included.', SIGNED_OUT]
				: ['They then only run the apps that exist.', SIGNED_OUT, 'Invitations they made are deleted.', ...updates(p)],
			warnings: up ? [] : [KNOWN],
			confirm: up ? 'Make administrator' : 'Make member'
		});
		if (!ok) return;
		stepWhy = `to change the role of ${p.username}`;
		stepVerb = up ? 'Make administrator' : 'Make member';
		await change('members.set_role', { id: p.id, role: up ? 'admin' : 'member' }, `${p.username} is now ${up ? 'an administrator' : 'a member'} and has to sign in again.`);
	}
	async function signOutPerson(p: Person) {
		quiet();
		const ok = await confirmDialog?.ask({
			title: `Sign ${p.username} out everywhere?`,
			lines: ['Every session and API token of theirs ends, the jobs they queued or are running are cancelled, and the invitations they made are deleted.', 'Their password and authenticator stay: they can sign in again.'],
			confirm: 'Sign out everywhere'
		});
		if (ok) await change('members.sign_out', { id: p.id }, `${p.username} is signed out everywhere.`);
	}
	async function remove(p: Person) {
		quiet();
		const r = await formDialog?.ask({
			title: `Remove ${p.username}?`,
			lines: [
				'Their sign-in, sessions, tokens, jobs and invitations end. A one-off command that is running goes on.',
				...updates(p),
				KNOWN
			],
			label: `Type ${p.username} to confirm`,
			value: '',
			match: p.username,
			invalid: `Type ${p.username} exactly as shown, then choose Remove person.`,
			confirm: 'Remove person',
			confirmHint: 'Remove person works once the name above matches exactly.',
			danger: true
		});
		// Focus stays on the button that opened the dialog, as with every other cancel.
		if (!r?.ok) return void (status = 'Cancelled. Nobody was removed.');
		await change('members.remove', { id: p.id, username: p.username }, `${p.username} was removed.`, p.username);
	}
	async function cancelInvite(i: Invite) {
		quiet();
		const ok = await confirmDialog?.ask({ title: `Cancel the invitation of ${i.username}?`, lines: ['The link stops working. You can invite the name again.'], confirm: 'Cancel invitation', danger: true });
		if (ok) await change('members.invite_cancel', { id: i.id }, `The invitation of ${i.username} was cancelled.`);
	}

	/** Which opening of the dialog an answer belongs to: a link is never shown under another invitation. */
	let opening = 0;
	function openInvite() {
		quiet();
		wipe();
		dlg?.open();
	}
	function wipe() {
		opening++;
		made = undefined; // the link is gone with the dialog
		name = nameError = dlgStatus = '';
		dlgError = null;
	}
	/** Escape while a request runs or while the link is shown: the dialog stays, and says why. */
	async function refused() {
		const why = made ? 'Choose "I have copied it" to close. The link cannot be shown again.' : 'The link is being made. Wait for it before closing this.';
		dlgStatus = '';
		await tick();
		dlgStatus = why;
	}
	function copied() {
		dlg?.close();
		status = 'The invitation is listed under Open invitations until it is used.';
	}
	async function invite(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		dlgError = null;
		const who = name.trim();
		nameError = /^[A-Za-z0-9._@-]{1,64}$/.test(who) ? '' : 'Use 1 to 64 letters, digits and . _ - @ only.';
		if (nameError) {
			await tick();
			return document.getElementById('invite-name')?.focus();
		}
		const mine = opening;
		busy = true;
		unrecorded = false;
		dlgStatus = 'Creating the invitation…';
		try {
			const out = await runAction<Made>('members.invite', { username: who }, giveUpAfter(30_000));
			if (mine !== opening) return;
			made = out;
			dlgStatus = unrecorded ? WARNING : 'Invitation created. The link is shown once.';
			await tick();
			document.getElementById('invite-link-heading')?.focus();
			await load(true);
		} catch (err) {
			if (mine !== opening) return;
			dlgStatus = '';
			if (err instanceof ApiError && err.status !== 401) {
				if (err.status === 409 && /already (called|invited)/.test(err.message)) {
					nameError = err.message;
					await tick();
					document.getElementById('invite-name')?.focus();
					return;
				}
				dlgError = err.code === 'network' ? unknownOutcome('close this, and if the name is under Open invitations, cancel it and invite again') : err.message;
				// the message says to close: that works from now on, not only once the list is read
				busy = false;
				await tick();
				dlgAlerts?.focus();
				if (err.code === 'network') void load(true);
			} else {
				dlg?.close();
				await fail(err);
			}
		} finally {
			busy = false;
		}
	}
	async function copyLink() {
		dlgStatus = made && (await copyText(made.link)) ? 'Link copied.' : 'Could not copy. Select the link and copy it yourself.';
	}
</script>

<SettingsSection section="People" description="Who can sign in to this panel. A member runs the apps that exist; an administrator decides what exists.">
	<Alerts bind:this={alerts} {error} {status} />

	<div class="stack">
		<Card id="people" title="People">
			{#snippet actions()}<button type="button" class="primary" onclick={openInvite}>Invite someone…</button>{/snippet}
			{#if !data}
				<p class="note">{loadFailed ? 'Status unknown: the people could not be read. Reload the page to try again.' : 'Loading…'}</p>
			{:else}
				{#if stale}<p class="note" data-testid="people-stale"><span aria-hidden="true">◌</span> This list may be out of date: it could not be read again. Reload the page.</p>{/if}
				<ResponsiveTable
					caption="People"
					hideCaption
					cardsWhenTight
					columns={[
						{ key: 'name', label: 'Name' },
						{ key: 'role', label: 'Role', phone: 'state' },
						{ key: 'seen', label: 'Last seen', phone: 'row' },
						{ key: 'access', label: 'Signed in', phone: 'row' },
						{ key: 'actions', label: 'Actions', phone: 'actions' }
					]}
					rows={data.people}
					rowKey={(p: Person) => p.id}
					rowLabel={(p: Person) => p.username}
					empty="Nobody."
				>
					{#snippet phone(p: Person)}
						<Line
							about="for {p.username}"
							menu={p.username === me.username ? [] : [
								{ label: p.role === 'admin' ? 'Make member…' : 'Make administrator…', disabled: busy, onpick: () => setRole(p) },
								{ label: 'Sign out…', disabled: busy, onpick: () => signOutPerson(p) },
								{ label: 'Remove…', danger: true, disabled: busy, onpick: () => remove(p) }
							]}
							facts={[`joined ${absolute(p.joined).slice(0, 10)}`, `last seen ${absolute(p.last_seen_at)}`, `${plural(p.sessions, 'session')}, ${plural(p.tokens, 'token')}, ${plural(p.passkeys, 'passkey')}`]}
						>
							{#snippet name()}{p.username}{p.username === me.username ? ' (you)' : ''}{/snippet}
							{#snippet badge()}<span>{roleWord(p.role)}</span>{/snippet}
							{#snippet note()}{#if p.username === me.username}Your own sign-in is under <a href="/settings/security">Security</a>.{/if}{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(p: Person, key: string)}
						{#if key === 'name'}<span class="wrap">{p.username}{p.username === me.username ? ' (you)' : ''}</span><span class="small">joined {absolute(p.joined).slice(0, 10)}</span>
						{:else if key === 'role'}{roleWord(p.role)}
						{:else if key === 'seen'}{absolute(p.last_seen_at)}
						{:else if key === 'access'}{plural(p.sessions, 'session')}, {plural(p.tokens, 'token')}, {plural(p.passkeys, 'passkey')}
						{:else if p.username === me.username}<span class="small">Your own sign-in is under <a href="/settings/security">Security</a>.</span>
						{:else}
							<span class="acts">
								<button type="button" onclick={() => setRole(p)} aria-disabled={busy ? 'true' : undefined}>{p.role === 'admin' ? 'Make member…' : 'Make administrator…'}<span class="sr">{' '}{p.username}</span></button>
								<button type="button" onclick={() => signOutPerson(p)} aria-disabled={busy ? 'true' : undefined}>Sign out…<span class="sr">{' '}{p.username}</span></button>
								<button type="button" onclick={() => remove(p)} aria-disabled={busy ? 'true' : undefined}>Remove…<span class="sr">{' '}{p.username}</span></button>
							</span>
						{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}
		</Card>

		{#if data}
			<Card id="invites" title="Open invitations">
				<ResponsiveTable
					caption="Open invitations"
					hideCaption
					cardsWhenTight
					columns={[
						{ key: 'name', label: 'Name' },
						{ key: 'by', label: 'Invited by', phone: 'detail' },
						{ key: 'expires', label: 'Expires', phone: 'row' },
						{ key: 'actions', label: 'Action', phone: 'actions' }
					]}
					rows={data.invitations}
					rowKey={(i: Invite) => i.id}
					rowLabel={(i: Invite) => i.username}
					empty="Nobody is waiting to join."
				>
					{#snippet phone(i: Invite)}
						<Line facts={[`invited by ${i.invited_by}`, `expires ${absolute(i.expires_at)}`]}>
							{#snippet name()}{i.username}{/snippet}
							{#snippet action()}<button type="button" class="line-button" onclick={() => cancelInvite(i)} aria-disabled={busy ? 'true' : undefined}>Cancel<span class="sr">{' '}the invitation of {i.username}</span></button>{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(i: Invite, key: string)}
						{#if key === 'name'}<span class="wrap">{i.username}</span>
						{:else if key === 'by'}<span class="wrap">{i.invited_by}</span>
						{:else if key === 'expires'}{absolute(i.expires_at)}
						{:else}<button type="button" onclick={() => cancelInvite(i)} aria-disabled={busy ? 'true' : undefined}>Cancel<span class="sr">{' '}the invitation of {i.username}</span></button>
						{/if}
					{/snippet}
				</ResponsiveTable>
			</Card>
		{/if}
	</div>
</SettingsSection>

<Dialog bind:this={dlg} title={made ? `Invitation for ${made.username}` : 'Invite someone'} onclose={wipe} dismissable={!made && !busy} onrefuse={refused}>
	<Alerts bind:this={dlgAlerts} error={dlgError} status={dlgStatus} />
	{#if made}
		<div role="group" aria-labelledby="invite-link-heading">
			<h3 id="invite-link-heading" tabindex="-1">Copy the link now</h3>
			<p>Send it to {made.username} yourself. It is shown only once and works once, until {absolute(made.expires_at)}. Whoever opens it first becomes this member.</p>
			<div class="codeblock"><code id="invite-link">{made.link}</code><button type="button" onclick={copyLink}>Copy link</button></div>
		</div>
		<div class="actions"><button type="button" class="primary" onclick={copied}>I have copied it</button></div>
	{:else}
		<form onsubmit={invite} aria-busy={busy} novalidate>
			<p>They join as a <strong>member</strong>: they deploy, redeploy, roll back, restart, promote and build the apps that exist, run their jobs and turn maintenance pages on.</p>
			<p>A member sees every project, its logs, its plain variables and config files, and the names of its secrets. They cannot reveal a secret or change settings, variables, domains or the server.</p>
			<p>A deploy runs new code with the app's secrets, and logs can print them: whoever can push to an app's repository can read its secrets.</p>
			<Field id="invite-name" label="Username" bind:value={name} autocomplete="off" hint="What they sign in with. To make an administrator, change the role after they joined." error={nameError} />
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Create link…</button>
				<button type="button" onclick={() => !busy && dlg?.close()} aria-disabled={busy ? 'true' : undefined}>Cancel</button>
			</div>
		</form>
	{/if}
</Dialog>
<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />
<StepUpDialog bind:this={stepUp} />

<style>
	h3:focus {
		outline: none;
	}
	.wrap {
		overflow-wrap: anywhere;
	}
	/* The card view on a narrow phone: the label above its value, so that the buttons have the card's width. */
	@media (max-width: 30rem) {
		.stack :global(.cards dl div) {
			display: grid;
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.small {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.acts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
</style>
