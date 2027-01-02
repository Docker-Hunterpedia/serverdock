<script lang="ts">
	import ActionRow from '../../../../lib/ActionRow.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	// Settings > Updates (plan 0010, 0027): the running and newest versions, the daily check and Update now,
	// with what happens said first: apps keep running, the proxy and the panel are away for seconds, a failed trial rolls
	// back by itself.
	import { onDestroy, onMount, untrack } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import GuideLink from '../../../../lib/GuideLink.svelte';
	import Mark from '../../../../lib/Mark.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { checkUpdate, releasePage, setTask } from '../../../../lib/maintenance';
	import { MaintView } from '../../../../lib/maintview.svelte';
	import { sentence } from '../../../../lib/services';
	import { docUrl } from '../../../../lib/site';
	import { absolute } from '../../../../lib/time';
	import { keepFocus, updateState } from '../../../../lib/update.svelte';

	const view = new MaintView();
	let alerts: Alerts | undefined = $state();
	view.focusAlerts = () => alerts?.focus();
	onMount(() => {
		void view.load();
	});
	onDestroy(() => {
		view.abort();
	});
	// The shell or the update dialog can learn of another version, or of the update's end, before this page does.
	$effect(() => {
		const last = updateState.last;
		untrack(() => {
			if (!view.m || !last || view.m === last) return;
			keepFocus();
			view.m = last;
		});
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
	// The dialog is the shell's, the same as the top bar opens; what happened shows here when it is closed.
	const update = () => updateState.open(() => view.load());
</script>

<SettingsSection section="Updates" description="The version running, the daily check and the last update." />
<Alerts error={view.error} links={view.links} status={view.status} bind:this={alerts} />

{#if !m}
	{#if !view.error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => view.load()}>Try again</button></div>{/if}
{:else}
	<Card id="updates" title="ServerDock updates">
		{#snippet actions()}
			<GuideLink href={docUrl('guides/update-serverdock/')} about="updating ServerDock" />
			<RefreshButton onclick={() => view.load(true)} />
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
				<p class="txt">Your apps keep running, but visitors may not reach them while ServerDock restarts. A failed trial rolls back by itself.
					{#if notes}<a href={notes} target="_blank" rel="noopener noreferrer">Release notes for {m.update.latest} (opens GitHub)</a>{/if}</p>
			{:else}
				<p class="txt"><span aria-hidden="true">◇</span> This install cannot update itself (its program is not in the data directory). Update it with <code>sudo serverdock upgrade</code> on the server.</p>
			{/if}
		{/if}
		<div class="acts update">
			{#if m.update.newer && !job?.busy && m.update.self_update}<button type="button" class="primary" onclick={update}>Update to {m.update.latest}</button>{/if}
		</div>
		<ActionRow name="Newest release">
			Asks for the newest release once.
			{#snippet action()}<button type="button" onclick={check} aria-disabled={view.busy ? 'true' : undefined}>Check now</button>{/snippet}
		</ActionRow>
		<ActionRow name="Daily check">
			{m.update.check_on ? 'Turning it off means no check is made unless you ask.' : 'Looks for a newer release once a day.'}
			{#snippet action()}<button type="button" onclick={toggle} aria-disabled={view.busy ? 'true' : undefined}>Turn the daily check {m.update.check_on ? 'off' : 'on'}</button>{/snippet}
		</ActionRow>
	</Card>
	<Card id="server-updates" title="Server (Linux) updates">
		<div class="textrow">
			<p class="note">The updates of the server itself, its restart and its automatic security updates are on the page of the server.</p>
			<a class="button" href="/servers/local/updates">Open server updates</a>
		</div>
	</Card>
{/if}

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
</style>
