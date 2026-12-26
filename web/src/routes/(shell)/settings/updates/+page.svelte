<script lang="ts">
	// Settings > Updates (plan 0010, 0027): the running and newest versions, the daily check and Update now (fresh two-factor),
	// with what happens said first: apps keep running, the proxy and the panel are away for seconds, a failed trial rolls
	// back by itself.
	import { onDestroy, onMount } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import HostUpdates from '../../../../lib/HostUpdates.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Mark from '../../../../lib/Mark.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { runAction, setStepUpHandler } from '../../../../lib/api';
	import { checkUpdate, releasePage, setTask, startUpdate } from '../../../../lib/maintenance';
	import { MaintView } from '../../../../lib/maintview.svelte';
	import { sentence } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	const view = new MaintView();
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	view.focusAlerts = () => alerts?.focus();
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(view.stepWhy, view.stepVerb));
		void view.load();
	});
	onDestroy(() => {
		view.abort();
		setStepUpHandler(undefined);
	});

	const m = $derived(view.m);
	const job = $derived(view.job);
	// A failed job that is the rollback the "Last update" line already explains is said once, there.
	const rolledBack = $derived(m?.update.job?.state === 'failed' && m.update.last?.outcome === 'rolled_back' && !!m.update.job.error?.startsWith('rolled back'));
	const notes = $derived(m?.update.latest ? releasePage(m.update.releases_url, m.update.latest) : '');

	const toggle = () =>
		view.run(
			'Saving…',
			async () => {
				if (!m) return undefined;
				const on = !m.update.check_on;
				view.stepWhy = 'to change the daily update check';
				view.stepVerb = 'Confirm';
				await setTask('update_check', on);
				await view.load();
				return on ? 'The daily update check is on.' : 'The daily update check is off. ServerDock no longer contacts GitHub on its own.';
			},
			'Nothing was changed: '
		);
	const check = () =>
		view.run(
			'Checking for a newer release…',
			async () => {
				const out = await checkUpdate();
				await view.load();
				return out.newer ? `ServerDock ${out.latest} is available.` : `ServerDock is up to date (${out.current}).`;
			},
			'Could not check for updates: '
		);
	async function update() {
		const v = m?.update.latest ?? '';
		// The restart cuts every open terminal (plan 0047): say how many. Not knowing does not stop the update.
		const list = await runAction<{ terminals: { state: string; kind: string }[] }>('terminal.list').then(
			(o) => o.terminals.filter((t) => t.state !== 'ended'),
			() => undefined
		);
		const open = list?.length ?? 0;
		const ok = await confirmDialog?.ask({
			title: `Update to ${v}?`,
			lines: [
				...(list ? [] : ['The open terminals could not be counted: the update ends any there are.']),
				'Apps keep running. The proxy and this panel are away for a few seconds while ServerDock restarts, longer if its database is migrated.',
				...(open ? [open === 1 ? '1 terminal is open: the update ends it.' : `${open} terminals are open: the update ends them.`] : []),
				...(list?.some((t) => t.kind === 'host') ? ['The shell on the server is open: what runs in it is cut off.'] : []),
				'It first waits for running jobs (up to 10 minutes), verifies the signed release and checks the new program.',
				'If the new version fails its trial, ServerDock puts the current version back by itself, and changes made during the trial are discarded.'
			],
			confirm: `Update to ${v}`
		});
		view.stepWhy = `to update ServerDock to ${v}`;
		view.stepVerb = 'Confirm';
		if (ok) await view.run('Starting the update…', async () => (await startUpdate(v), await view.load(), 'The update is queued. This page says when it has finished; use Refresh.'), 'The update was not started: ');
	}
</script>

<SettingsSection section="Updates" description="The version running, the daily check and the last update." />
<Alerts error={view.error} links={view.links} status={view.status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />
<StepUpDialog bind:this={stepUp} />

{#if !m}
	{#if !view.error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => view.load()}>Try again</button></div>{/if}
{:else}
	<Card id="updates" title="ServerDock updates">
		{#snippet actions()}
			<button type="button" onclick={() => view.load(true)}>Refresh</button>
		{/snippet}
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
			{#if m.update.newer && !job?.busy && m.update.self_update}<button type="button" class="primary" onclick={update} aria-disabled={view.busy ? 'true' : undefined}>Update to {m.update.latest}</button>{/if}
			<button type="button" onclick={check} aria-disabled={view.busy ? 'true' : undefined}>Check now</button>
			<button type="button" onclick={toggle} aria-disabled={view.busy ? 'true' : undefined}>Turn the daily check {m.update.check_on ? 'off' : 'on'}</button>
		</div>
	</Card>
	<HostUpdates why={(t) => ((view.stepWhy = t), (view.stepVerb = 'Confirm'))} />
{/if}

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
</style>
