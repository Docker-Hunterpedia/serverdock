<script lang="ts">
	import ActionRow from '../../../../lib/ActionRow.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	// Settings > Backups > Overview (plan 0010, 0027): the daily panel backup, the passphrase (a dialog), the copies off this
	// server and the dismissed notices. The passphrase is never kept by the server; restore has its own page (plan 0054).
	import { getContext } from 'svelte';
	import Card from '../../../../lib/Card.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Field from '../../../../lib/Field.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { tick } from 'svelte';
	import { MIN_PASSPHRASE, runNow, setPassphrase, setTask, showDismissed } from '../../../../lib/maintenance';
	import type { MaintView } from '../../../../lib/maintview.svelte';
	import { absolute } from '../../../../lib/time';

	const view = getContext<MaintView>('maint');
	const m = $derived(view.m);
	const newest = $derived(m?.backup.archives[0]);

	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let pass = $state('');
	let pass2 = $state('');
	let passErr = $state('');
	let pass2Err = $state('');
	let dlgError: string | null = $state(null);
	let dlgLinks: { id: string; text: string }[] = $state([]);
	let warnings: string[] = $state([]);
	let acceptWeak = $state(false);
	let saving = $state(false);

	function wipe() {
		pass = pass2 = '';
		passErr = pass2Err = '';
		dlgError = null;
		dlgLinks = [];
		warnings = [];
		acceptWeak = false;
	}
	async function dlgStop(msg: string, l: { id: string; text: string }[]) {
		dlgError = msg;
		dlgLinks = l;
		await tick();
		dlgAlerts?.focus();
	}
	async function savePassphrase(e: SubmitEvent) {
		e.preventDefault();
		if (saving) return;
		passErr = [...pass].length < MIN_PASSPHRASE ? `Use at least ${MIN_PASSPHRASE} characters. Several unrelated words are easy to remember and hard to guess.` : '';
		pass2Err = !passErr && pass2 !== pass ? 'The two passphrases are not the same.' : '';
		if (passErr || pass2Err) {
			const l = passErr ? [{ id: 'b-pass', text: `Backup passphrase: ${passErr}` }] : [{ id: 'b-pass2', text: `Repeat the passphrase: ${pass2Err}` }];
			return dlgStop('The passphrase was not set. Fix the problem and try again.', l);
		}
		view.stepWhy = 'to set the backup passphrase';
		view.stepVerb = 'Confirm';
		saving = true;
		dlgError = null;
		try {
			const out = await setPassphrase(pass, acceptWeak);
			if (!out.set) {
				warnings = out.warnings;
				await dlgStop('The passphrase was not set: it looks weak. Choose another one, or tick "Use it anyway".', [
					{ id: 'weak-warnings', text: 'Why it looks weak' },
					{ id: 'b-weak', text: 'Use it anyway' }
				]);
				return;
			}
			dlg?.close();
			await view.load();
			view.say('Passphrase set. Write it down somewhere safe: without it no archive can be restored, and ServerDock cannot show it again.');
		} catch (err) {
			dlg?.close();
			await view.fail(err, 'The passphrase was not set: ');
		} finally {
			saving = false;
		}
	}

	const backupNow = () =>
		m?.backup.passphrase_set
			? view.run('Queuing a backup…', async () => (await runNow(), 'Queued. The archive is listed once it is written and verified; use Refresh in a minute.'), 'The backup was not queued: ')
			: view.stop('Set a passphrase first: without one no archive can be made.', []);
	const toggleDaily = () =>
		view.run(
			'Saving…',
			async () => {
				if (!m) return undefined;
				const on = !m.backup.daily_on;
				await setTask('state_backup', on);
				await view.load();
				return on ? 'The daily backup is on.' : 'The daily backup is off. The Projects page says so once the newest archive is more than 48 hours old.';
			},
			'Nothing was changed: '
		);
	const toggleOffsite = () =>
		view.run(
			'Saving…',
			async () => {
				if (!m?.backup.remote) return undefined;
				const on = !m.backup.remote.enabled;
				await setTask('state_backup_upload', on);
				await view.load();
				return on ? 'Off-site copies are on. The next state backup is copied to the target chosen under Storage.' : 'Off-site copies are off. State backups stay on this server only.';
			},
			'Nothing was changed: '
		);
	const showAgain = () =>
		view.run(
			'Saving…',
			async () => {
				await showDismissed();
				await view.load();
				return 'Dismissed notices and the Getting started checklist are shown again on the Projects page.';
			},
			'Nothing was changed: '
		);
	const strengthWords = (s: string) => (s === 'strong' ? 'Strong enough for off-site copies' : s === 'weak' ? 'Weak: off-site copies wait for a stronger passphrase' : 'Not checked: set it again so ServerDock can check it');
</script>

{#if !m}
	{#if !view.error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => view.load()}>Try again</button></div>{/if}
{:else}
	<div class="stack">
		<Card id="backups" title="Daily panel backup">
			{#snippet actions()}
				<RefreshButton onclick={() => view.load(true)} />
			{/snippet}
			<p class="txt">Every day ServerDock backs up its database, keys and certificates into one encrypted archive. Your apps' own data (volumes) is not in it.</p>
			{#if m.backup.local_only}
				<p class="txt local" data-testid="local-only">
					<span aria-hidden="true">◇</span> <strong>Stored only on this server</strong>, in <code>{m.backup.directory}</code>. If this server's disk is lost, so are they: copy them off it by hand.
				</p>
			{:else}
				<p class="txt" data-testid="has-remote">Archives are written to <code>{m.backup.directory}</code> and copied to the target chosen under Storage.</p>
			{/if}
			<dl class="kv">
				<dt>Passphrase</dt>
				<dd data-testid="passphrase-state">{#if m.backup.passphrase_set}<span aria-hidden="true">●</span> Set{#if m.backup.key_fp}{' · key '}<code>{m.backup.key_fp}</code>{/if}{:else}<StatusIcon name="warn" /> Not set: no state backup exists{/if}</dd>
				<dt>Daily backup</dt>
				<dd>{m.backup.daily_on ? 'On' : 'Off'}{#if m.backup.daily_on && m.backup.next_run}{' '}(next run {absolute(m.backup.next_run)}){/if}</dd>
				<dt>Newest archive</dt>
				<dd>{#if newest}{absolute(newest.created)}{#if m.backup.stale}{' '}<StatusIcon name="warn" /> more than 48 hours old{/if}{:else}None yet{/if}</dd>
				<dt>Last run</dt>
				<dd>{#if m.backup.last}{absolute(m.backup.last.at)}: {m.backup.last.outcome === 'ok' ? 'Done' : m.backup.last.outcome === 'skipped' ? 'Skipped' : 'Failed'}. {m.backup.last.message}{:else}Not run yet{/if}</dd>
			</dl>
			<ActionRow name="Back up now">
				Queues one archive of the panel’s state.
				{#snippet action()}<button type="button" onclick={backupNow} aria-disabled={view.busy || !m.backup.passphrase_set ? 'true' : undefined}>Back up now</button>{/snippet}
			</ActionRow>
			<ActionRow name="Daily backup">
				{m.backup.daily_on ? 'Turning it off means archives are made only when you ask.' : 'Makes one archive every day.'}
				{#snippet action()}<button type="button" onclick={toggleDaily} aria-disabled={view.busy ? 'true' : undefined}>Turn the daily backup {m.backup.daily_on ? 'off' : 'on'}</button>{/snippet}
			</ActionRow>
			<ActionRow name="Passphrase">
				Every archive is encrypted with it and cannot be opened without it.
				{#snippet action()}<button type="button" onclick={() => dlg?.open()}>{m.backup.passphrase_set ? 'Change passphrase…' : 'Set a passphrase…'}</button>{/snippet}
			</ActionRow>
		</Card>

		{#if m.backup.remote}
			{const r = $derived(m.backup.remote)}
			<Card id="offsite" title="Copies off this server">
				<p class="txt">Each copy holds everything needed to rebuild this server, including its master key and every secret, encrypted with your backup passphrase. Anyone who can read the bucket and knows the passphrase can open it.</p>
				<dl class="kv" data-testid="offsite">
					<dt>Copy off this server</dt>
					<dd>{r.enabled ? (r.passphrase_strength === 'strong' ? 'On' : 'On, waiting for a stronger passphrase') : 'Off'}{#if !r.target_configured}{' · '}no S3 target is saved. <a href="/settings/backups/storage">Set one in Storage</a>{/if}</dd>
					<dt>Passphrase</dt>
					<dd>{strengthWords(r.passphrase_strength)}</dd>
					{#if r.location}<dt>Location</dt><dd><code>{r.location}</code></dd>{/if}
					<dt>Copies</dt>
					<dd>{r.copies}{#if r.newest}{', newest '}{absolute(r.newest)}{/if}{#if r.kept_by_bucket_count > 0}{' · '}{r.kept_by_bucket_count} older {r.kept_by_bucket_count === 1 ? 'copy is' : 'copies are'} kept by the bucket's lock or lifecycle rule{/if}</dd>
					{#if r.last_error}<dt>Last problem</dt><dd><StatusIcon name="error" /> {r.last_error}</dd>{/if}
				</dl>
				<ActionRow name="Off-site copies">
					{r.enabled ? 'Turning it off keeps state backups on this server only.' : 'Each new state backup is also copied off this server.'}
					{#snippet action()}<button type="button" onclick={toggleOffsite} aria-disabled={view.busy ? 'true' : undefined}>Turn off-site copies {r.enabled ? 'off' : 'on'}</button>{/snippet}
				</ActionRow>
				<ActionRow name="Where copies go">
					The target is chosen under Storage.
					{#snippet action()}<a href="/settings/backups/storage" class="button">Open Storage</a>{/snippet}
				</ActionRow>
			</Card>
		{/if}

		<Card id="restore" title="Restore">
			<ActionRow name="Restore from a backup">
				Brings ServerDock back, after a practice run that changes nothing.
				{#snippet action()}<a href="/settings/backups/restore" class="button">Restore ServerDock…</a>{/snippet}
			</ActionRow>
		</Card>

		<Card id="notices" title="Notices">
			<ActionRow name="Dismissed notices">
				Shows them again in every browser, with the Getting started checklist.
				{#snippet action()}<button type="button" onclick={showAgain} aria-disabled={view.busy ? 'true' : undefined}>Show dismissed notices</button>{/snippet}
			</ActionRow>
		</Card>
		<p class="txt after">Database backups and their schedules are on each database's page, in the cards Backup schedule and Backups. <a href="/databases">Go to Databases</a></p>
	</div>
{/if}

<Dialog bind:this={dlg} title={m?.backup.passphrase_set ? 'Change the backup passphrase' : 'Set a backup passphrase'} onclose={wipe}>
	<p>
		ServerDock keeps only a public key made from the passphrase: it can back up on its own but cannot open an archive. You need the passphrase to restore.
		{#if m?.backup.passphrase_set}Archives made before a change still need the passphrase they were made with, so keep the old one too.{/if}
	</p>
	<Alerts error={dlgError} links={dlgLinks} bind:this={dlgAlerts} />
	<form novalidate onsubmit={savePassphrase} aria-busy={saving}>
		<Field id="b-pass" label="Backup passphrase" type="password" bind:value={pass} autocomplete="new-password" error={passErr} hint="At least 12 characters. Several unrelated words work well." />
		<Field id="b-pass2" label="Repeat the passphrase" type="password" bind:value={pass2} autocomplete="new-password" error={pass2Err} />
		{#if warnings.length}
			<ul class="plain" id="weak-warnings" role="list" tabindex="-1" aria-label="Why the passphrase looks weak" data-testid="weak-warnings">{#each warnings as w (w)}<li><StatusIcon name="warn" /> {w}</li>{/each}</ul>
			<label class="check"><input id="b-weak" type="checkbox" bind:checked={acceptWeak} aria-describedby="weak-warnings" /> Use it anyway</label>
		{/if}
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={saving ? 'true' : undefined}>{m?.backup.passphrase_set ? 'Change passphrase…' : 'Set passphrase…'}</button>
			<button type="button" onclick={() => dlg?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.after {
		margin-top: 0.875rem;
	}
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	:global(.kv) + .txt {
		margin-top: 0.75rem;
	}
	.local {
		border-inline-start: 3px solid var(--field);
		padding-inline-start: 0.75rem;
	}
	.plain {
		list-style: none;
		padding: 0;
		margin: 0 0 0.5rem;
	}
	.check {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.check input {
		width: 1.25rem;
		height: 1.25rem;
	}
</style>
