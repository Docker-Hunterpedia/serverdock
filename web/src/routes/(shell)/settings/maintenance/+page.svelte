<script lang="ts">
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import Mark from '../../../../lib/Mark.svelte';
	// Settings > Backups and updates (plan 0010). Backups: ServerDock's own state archives, encrypted with a passphrase
	// the server never keeps and stored only on this server (the page says so every time); restore is a console command,
	// never a button. Updates: the running and newest versions and Update now (fresh two-factor), with what happens said
	// first: apps keep running, the proxy and the panel are away for seconds, a failed trial rolls back by itself.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, setStepUpHandler, signedOutReason } from '../../../../lib/api';
	import { MIN_PASSPHRASE, checkUpdate, getMaintenance, jobWords, releasePage, runNow, setPassphrase, setTask, showDismissed, sizeText, startUpdate, type Maintenance } from '../../../../lib/maintenance';
	import { mutationMessage, sentence } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	let m: Maintenance | undefined = $state();
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let reloading = false;
	let ctrl: AbortController | undefined;
	let busy = $state(false);
	let pass = $state('');
	let pass2 = $state('');
	let passErr = $state('');
	let pass2Err = $state('');
	let warnings: string[] = $state([]);
	let acceptWeak = $state(false);

	const job = $derived(jobWords(m?.update.job));
	// A failed job that is the rollback the "Last update" line already explains is said once, there.
	const rolledBack = $derived(m?.update.job?.state === 'failed' && m.update.last?.outcome === 'rolled_back' && !!m.update.job.error?.startsWith('rolled back'));
	const newest = $derived(m?.backup.archives[0]);
	const notes = $derived(m?.update.latest ? releasePage(m.update.releases_url, m.update.latest) : '');

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await getMaintenance(c.signal);
			if (c !== ctrl) return;
			m = out;
			error = null;
			if (announce) say(`Updated. ${out.backup.archives.length} ${out.backup.archives.length === 1 ? 'archive' : 'archives'} on this server.${out.update.newer ? ` ServerDock ${out.update.latest} is available.` : ''}`);
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.code === 'network' && job?.busy) return say('ServerDock is restarting for the update. Use Refresh in a few seconds.');
			await fail(e, 'Could not load this page. ');
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepWhy));
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
	});

	function say(s: string) {
		error = null;
		links = [];
		status = s;
	}
	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function fail(e: unknown, prefix: string) {
		if (e instanceof Cancelled) return say('Nothing was changed: the two-factor check was cancelled.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (e.status === 409 && !reloading) {
			reloading = true;
			await load().finally(() => (reloading = false));
		}
		await stop(prefix + mutationMessage(e) + (e.status === 409 ? ' Reloaded.' : ''));
	}
	/** Runs one action with the page busy; the result sentence comes from ok, a refusal goes to the alert. */
	async function run(start: string, f: () => Promise<string | undefined>, prefix: string) {
		if (busy) return;
		busy = true;
		say(start);
		try {
			const s = await f();
			if (s !== undefined) say(s);
		} catch (e) {
			await fail(e, prefix);
		} finally {
			busy = false;
		}
	}

	async function savePassphrase(e: SubmitEvent) {
		e.preventDefault();
		passErr = [...pass].length < MIN_PASSPHRASE ? `Use at least ${MIN_PASSPHRASE} characters. Several unrelated words are easy to remember and hard to guess.` : '';
		pass2Err = !passErr && pass2 !== pass ? 'The two passphrases are not the same.' : '';
		if (passErr || pass2Err) {
			const l = passErr ? [{ id: 'b-pass', text: `Backup passphrase: ${passErr}` }] : [{ id: 'b-pass2', text: `Repeat the passphrase: ${pass2Err}` }];
			return stop('The passphrase was not set. Fix the problem and try again.', l);
		}
		stepWhy = 'to set the backup passphrase';
		await run(
			'Setting the passphrase…',
			async () => {
				const out = await setPassphrase(pass, acceptWeak);
				if (!out.set) {
					warnings = out.warnings;
					await stop('The passphrase was not set: it looks weak. Choose another one, or tick "Use it anyway".', [
						{ id: 'weak-warnings', text: 'Why it looks weak' },
						{ id: 'b-weak', text: 'Use it anyway' }
					]);
					return undefined;
				}
				pass = pass2 = '';
				warnings = [];
				acceptWeak = false;
				await load();
				return 'Passphrase set. Write it down somewhere safe: without it no archive can be restored, and ServerDock cannot show it again.';
			},
			'The passphrase was not set: '
		);
	}

	const backupNow = () =>
		m?.backup.passphrase_set
			? run('Queuing a backup…', async () => (await runNow(), 'Queued. The archive is listed here once it is written and verified; use Refresh in a minute.'), 'The backup was not queued: ')
			: stop('Set a passphrase first: without one no archive can be made.', [{ id: 'b-pass', text: 'Backup passphrase' }]);

	const SECRET_RESTORE_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/restore-from-s3.md';
	const toggleOffsite = () =>
		run('Saving…', async () => {
			if (!m?.backup.remote) return undefined;
			const on = !m.backup.remote.enabled;
			stepWhy = 'to change off-site copies of state backups';
			await setTask('state_backup_upload', on);
			await load();
			return on ? 'Off-site copies are on. The next state backup is copied to the S3 target.' : 'Off-site copies are off. State backups stay on this server only.';
		}, 'Nothing was changed: ');
	const showAgain = () =>
		run('Saving…', async () => {
			await showDismissed();
			await load();
			return 'Dismissed notices and the Getting started checklist are shown again on the Overview.';
		}, 'Nothing was changed: ');
	const strengthWords = (s: string) => (s === 'strong' ? 'Strong enough for off-site copies' : s === 'weak' ? 'Weak: off-site copies wait for a stronger passphrase' : 'Not checked: set it again so ServerDock can check it');

	const toggle = (task: 'state_backup' | 'update_check') =>
		run('Saving…', async () => {
			if (!m) return undefined;
			const on = task === 'state_backup' ? !m.backup.daily_on : !m.update.check_on;
			stepWhy = task === 'state_backup' ? 'to change the daily backup' : 'to change the daily update check';
			await setTask(task, on);
			await load();
			if (task === 'state_backup') return on ? 'The daily backup is on.' : 'The daily backup is off. The Overview says so once the newest archive is more than 48 hours old.';
			return on ? 'The daily update check is on.' : 'The daily update check is off. ServerDock no longer contacts GitHub on its own.';
		}, 'Nothing was changed: ');

	const check = () =>
		run('Checking for a newer release…', async () => {
			const out = await checkUpdate();
			await load();
			return out.newer ? `ServerDock ${out.latest} is available.` : `ServerDock is up to date (${out.current}).`;
		}, 'Could not check for updates: ');

	async function update() {
		const v = m?.update.latest ?? '';
		const ok = await confirmDialog?.ask({
			title: `Update to ${v}?`,
			lines: [
				'Apps keep running. The proxy and this panel are away for a few seconds while ServerDock restarts, longer if its database is migrated.',
				'It first waits for running jobs (up to 10 minutes), verifies the signed release and checks the new program.',
				'If the new version fails its trial, ServerDock puts the current version back by itself, and changes made during the trial are discarded.'
			],
			confirm: `Update to ${v}`
		});
		stepWhy = `to update ServerDock to ${v}`;
		if (ok) await run('Starting the update…', async () => (await startUpdate(v), await load(), 'The update is queued. This page says when it has finished; use Refresh.'), 'The update was not started: ');
	}
</script>

<svelte:head>
	<title>Panel backups and updates · ServerDock</title>
</svelte:head>

<PageHeading>Panel backups and updates</PageHeading>

<Alerts {error} {links} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />
<StepUpDialog bind:this={stepUp} />

{#if !m}
	{#if !error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => load()}>Try again</button></div>{/if}
{:else}
	<div class="stack">
		<Card id="backups" title="State backups" strong>
			{#snippet actions()}
				<button type="button" onclick={() => load(true)}>Refresh</button>
			{/snippet}
			<p class="txt">Every day ServerDock backs up its database, keys and certificates into one encrypted archive. Your apps' own data (volumes) is not in it.</p>
			{#if m.backup.local_only}
				<p class="txt local" data-testid="local-only">
					<span aria-hidden="true">◇</span> <strong>Stored only on this server</strong>, in <code>{m.backup.directory}</code>. If this server's disk is lost, so are they: copy them off it by hand.
				</p>
			{:else}
				<p class="txt" data-testid="has-remote">Archives are written to <code>{m.backup.directory}</code> and copied to your S3 target.</p>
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
			<div class="acts">
				<button type="button" onclick={backupNow} aria-disabled={busy || !m.backup.passphrase_set ? 'true' : undefined}>Back up now</button>
				<button type="button" onclick={() => toggle('state_backup')} aria-disabled={busy ? 'true' : undefined}>Turn the daily backup {m.backup.daily_on ? 'off' : 'on'}</button>
			</div>
			{#if m.backup.remote}
				{@const r = m.backup.remote}
				<h3>Off-site copies</h3>
				<p class="txt">Each copy holds everything needed to rebuild this server, including its master key and every secret, encrypted with your backup passphrase. Anyone who can read the bucket and knows the passphrase can open it.</p>
				<dl class="kv" data-testid="offsite">
					<dt>Copy to S3</dt>
					<dd>{r.enabled ? (r.passphrase_strength === 'strong' ? 'On' : 'On, waiting for a stronger passphrase') : 'Off'}{#if !r.target_configured}{' · '}no S3 target is saved. <a href="/settings/backups">Set one in Database backups</a>{/if}</dd>
					<dt>Passphrase</dt>
					<dd>{strengthWords(r.passphrase_strength)}</dd>
					{#if r.location}<dt>Location</dt><dd><code>{r.location}</code></dd>{/if}
					<dt>Copies</dt>
					<dd>{r.copies}{#if r.newest}{', newest '}{absolute(r.newest)}{/if}{#if r.kept_by_bucket_count > 0}{' · '}{r.kept_by_bucket_count} older {r.kept_by_bucket_count === 1 ? 'copy is' : 'copies are'} kept by the bucket's lock or lifecycle rule{/if}</dd>
					{#if r.last_error}<dt>Last problem</dt><dd><StatusIcon name="error" /> {r.last_error}</dd>{/if}
				</dl>
				{#if r.items?.length}
					<ul class="rows act" role="list" data-testid="remote-copies">
						{#each r.items as c (c.name)}<li><code>{c.name}</code> <small>{absolute(c.uploaded_at)}, {sizeText(c.size)}{#if c.key_fp}{', needs the passphrase of key '}<code>{c.key_fp}</code>{/if}{#if c.kept_by_bucket}{', kept by the bucket'}{/if}</small></li>{/each}
					</ul>
				{/if}
				<div class="acts">
					<button type="button" onclick={toggleOffsite} aria-disabled={busy ? 'true' : undefined}>Turn off-site copies {r.enabled ? 'off' : 'on'}</button>
				</div>
				<p class="txt"><a href={SECRET_RESTORE_URL} target="_blank" rel="noopener noreferrer">Restore from S3 (opens GitHub)</a></p>
			{/if}
			{#if m.backup.archives.length}
				<h3>Archives on this server</h3>
				<ul class="rows act" role="list" data-testid="archives">
					{#each m.backup.archives as a (a.name)}<li><code>{a.name}</code> <small>{absolute(a.created)}, {sizeText(a.size)}</small></li>{/each}
				</ul>
			{/if}
			<p class="txt">
				To copy one off, check it (<code>state restore --rehearse</code>) or restore it from the server's console, see
				<a href="https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/install.md#state-backups-and-restore" target="_blank" rel="noopener noreferrer">State backups and restore (opens GitHub)</a>.
			</p>
		</Card>

		<Card id="pass" title={m.backup.passphrase_set ? 'Change the backup passphrase' : 'Set a backup passphrase'}>
			<p class="txt">
				ServerDock keeps only a public key made from the passphrase: it can back up on its own but cannot open an archive. You need the passphrase to restore.
				{#if m.backup.passphrase_set}Archives made before a change still need the passphrase they were made with.{/if}
			</p>
			<form novalidate onsubmit={savePassphrase} aria-busy={busy}>
				<Field id="b-pass" label="Backup passphrase" type="password" bind:value={pass} autocomplete="new-password" error={passErr} hint="At least 12 characters. Several unrelated words work well." />
				<Field id="b-pass2" label="Repeat the passphrase" type="password" bind:value={pass2} autocomplete="new-password" error={pass2Err} />
				{#if warnings.length}
					<ul class="plain" id="weak-warnings" role="list" tabindex="-1" aria-label="Why the passphrase looks weak" data-testid="weak-warnings">{#each warnings as w (w)}<li><StatusIcon name="warn" /> {w}</li>{/each}</ul>
					<label class="check"><input id="b-weak" type="checkbox" bind:checked={acceptWeak} aria-describedby="weak-warnings" /> Use it anyway</label>
				{/if}
				<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{m.backup.passphrase_set ? 'Change passphrase' : 'Set passphrase'}</button></div>
			</form>
		</Card>

		<Card id="notices" title="Notices">
			<p class="txt">A notice you dismissed on the Overview stays hidden in every browser, and so does the Getting started checklist.</p>
			<div class="acts"><button type="button" onclick={showAgain} aria-disabled={busy ? 'true' : undefined}>Show dismissed notices</button></div>
		</Card>

		<Card id="updates" title="Updates">
			<dl class="kv">
				<dt>Running</dt>
				<dd data-testid="current">ServerDock {m.update.current}</dd>
				<dt>Newest release</dt>
				<dd data-testid="latest">{#if m.update.latest}{m.update.latest}: {m.update.newer ? 'available' : 'up to date'}{#if m.update.checked_at}{' '}(checked {absolute(m.update.checked_at)}){/if}{:else}Not checked yet{/if}</dd>
				<dt>Daily check</dt>
				<dd>{m.update.check_on ? 'On' : 'Off'}</dd>
				<dt>Last update</dt>
				<dd data-testid="last-update">
					{#if !m.update.last}None on this server yet{:else if m.update.last.outcome === 'rolled_back'}<StatusIcon name="warn" /> Rolled back: {m.update.last.from} to {m.update.last.to} failed its trial ({absolute(m.update.last.at)}). {m.update.last.from} is serving again; changes made during the trial were discarded.{#if m.update.last.audit_id}{' '}Audit row {m.update.last.audit_id}.{/if}{:else}Updated from {m.update.last.from} to {m.update.last.to} ({absolute(m.update.last.at)}){/if}
				</dd>
			</dl>
			{#if m.update.last_check?.outcome === 'failed'}<p class="txt"><StatusIcon name="error" /> The last check failed: {m.update.last_check.message}</p>{/if}
			{#if job && !rolledBack}<p class="txt" data-testid="job"><Mark symbol={job.symbol} icon={job.icon} /> {job.word}.{#if m.update.job?.error}{' '}{sentence(m.update.job.error)}{/if}</p>{/if}
			{#if m.update.stale_file}<p class="txt"><StatusIcon name="warn" /> An update file for another version was found and ignored. Run <code>sudo serverdock status</code> on the server.</p>{/if}
			{#if m.update.newer && !job?.busy}
				{#if m.update.self_update}
					<p class="txt">Apps keep running. The proxy and this panel are away for a few seconds while ServerDock restarts. A failed trial rolls back by itself.
						{#if notes}<a href={notes} target="_blank" rel="noopener noreferrer">Release notes for {m.update.latest} (opens GitHub)</a>{/if}</p>
				{:else}
					<p class="txt"><span aria-hidden="true">◇</span> This install cannot update itself (its program is not in the data directory). Update it with <code>sudo serverdock upgrade</code> on the server.</p>
				{/if}
			{/if}
			<div class="acts">
				{#if m.update.newer && !job?.busy && m.update.self_update}<button type="button" class="primary" onclick={update} aria-disabled={busy ? 'true' : undefined}>Update to {m.update.latest}</button>{/if}
				<button type="button" onclick={check} aria-disabled={busy ? 'true' : undefined}>Check now</button>
				<button type="button" onclick={() => toggle('update_check')} aria-disabled={busy ? 'true' : undefined}>Turn the daily check {m.update.check_on ? 'off' : 'on'}</button>
			</div>
		</Card>
	</div>
{/if}

<style>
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
	h3 {
		font-size: 1rem;
		margin: 1rem 0 0.25rem;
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
	.rows small {
		display: block;
	}
</style>
