<script lang="ts">
	// How the newest load went (plan 0057, D3 and D4), in the server's words. What is no longer so (a backup was put back,
	// the new volume is in use) is not repeated.
	import StatusIcon from './StatusIcon.svelte';
	import { countLines, stageWords, type Load, type Outside, type Report } from './loads';
	import { absolute } from './time';

	let { load, database = false, id, backup = false }: { load: Load; database?: boolean; id?: string; /** A backup of just before the load can be put back. */ backup?: boolean } = $props();
	const report = $derived((load.result ?? {}) as Report);
	const outside = $derived(load.outside as Outside | undefined);
	const accounts = $derived<[string, string[] | undefined][]>([
		['New accounts', report.new_accounts],
		['Accounts that changed', report.changed_accounts],
		['Accounts that are gone', report.gone_accounts],
		['New databases', report.new_databases]
	]);
</script>

<div class="load" data-testid="load-status" {id}>
	{#if load.state === 'running'}
		<p><StatusIcon name="info" /> A load is running: <bdi>{load.name}</bdi>. {database ? stageWords(load.stage) : 'The files are written into a new volume.'} Choose Refresh to follow it.</p>
	{:else if load.put_back}
		<p><StatusIcon name="ok" /> The backup from {absolute(load.put_back)} was put back after <bdi>{load.name}</bdi> was loaded.</p>
	{:else if load.state === 'done'}
		<p><StatusIcon name="ok" /> <bdi>{load.name}</bdi> was loaded, {absolute(load.finished_at ?? load.created_at)}.{load.waiting ? ' The new volume is not in use until you switch to it.' : ''}</p>
		{#if database}
			{#each countLines(report) as line (line)}<p>{line}</p>{/each}
			{#if load.pre_backup}<p>To go back to the data of before: Restore on backup {load.pre_backup}, taken just before the load.</p>{/if}
		{/if}
	{:else if load.state === 'incomplete'}
		<p class="error"><StatusIcon name="error" /> {load.message}</p>
		{#if !backup}<p>No backup of just before the load can be put back here. Restore an older backup, or load a whole dump again.</p>{/if}
	{:else if load.state === 'failed' && load.message && load.message !== 'cancelled'}
		<p class="error"><StatusIcon name="error" /> Loading <bdi>{load.name}</bdi> failed, {absolute(load.finished_at ?? load.created_at)}: {load.message}</p>
	{/if}
	{#if database && load.state !== 'running'}
		{#each accounts as [title, names] (title)}
			{#if names?.length}<p>{title}: <bdi>{names.join(', ')}</bdi>.</p>{/if}
		{/each}
		{#if report.new_accounts?.length || report.changed_accounts?.length || report.new_databases?.length}
			<p><StatusIcon name="warn" /> These came with the file. Remove what you did not expect. A file that ran with all rights can also hide what it did.</p>
		{/if}
		{#if report.sign_in_unchecked}<p><StatusIcon name="warn" /> Whether the database still refuses a wrong password could not be checked. It is checked again before access from outside opens.</p>{/if}
		{#if report.lists_unknown}<p><StatusIcon name="warn" /> The accounts could not be compared. Check them before you open access from outside.</p>{/if}
		{#if outside}<p><StatusIcon name="info" /> Access from outside was turned off before loading (port {outside.port}). Turn it on again under Access when you have looked at the data.</p>{/if}
		{#if report.not_started?.length && !load.put_back}<p class="error"><StatusIcon name="error" /> These apps could not be started again: {report.not_started.join(', ')}. Start them on their pages.</p>{/if}
	{/if}
</div>

<style>
	.load p {
		overflow-wrap: anywhere;
	}
</style>
