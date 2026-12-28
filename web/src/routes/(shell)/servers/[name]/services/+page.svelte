<script lang="ts">
	// PREVIEW (phase 3, S2): the server's system services.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import MenuButton, { type MenuEntry } from '../../../../../lib/MenuButton.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { units, type Unit } from '../../../../../lib/preview/services.svelte';
	import { serverPath } from '../../../../../lib/servers';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let show = $state<'all' | 'important' | 'failed'>('important');
	let query = $state('');
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();

	const FILTERS = [
		['important', 'Important', (u: Unit) => !!u.important],
		['failed', 'Failed', (u: Unit) => u.state === 'Failed'],
		['all', 'All', () => true]
	] as const;
	const rows = $derived(units.list.filter((u) => FILTERS.find((f) => f[0] === show)![2](u) && `${u.name} ${u.about}`.toLowerCase().includes(query.trim().toLowerCase())));

	async function act(u: Unit, verb: 'Start' | 'Stop' | 'Restart') {
		if (verb !== 'Start') {
			const ok = await risk?.ask({
				title: `${verb} ${u.name} on ${server}?`,
				happens: verb === 'Stop' ? u.stop : u.restart,
				keeps: u.unit === 'docker.service' ? 'Volumes and databases are not changed.' : 'Your apps keep running.',
				confirm: `${verb} ${u.name}`,
				code: !!u.risky,
				danger: verb === 'Stop' || u.unit === 'docker.service'
			});
			if (!ok) return;
		}
		job?.run({
			title: `${verb} ${u.name} on ${server}`,
			steps: [verb === 'Stop' ? 'Stopping' : verb === 'Start' ? 'Starting' : 'Restarting', 'Checking its state'],
			done: verb === 'Stop' ? `${u.name} is stopped.` : `${u.name} is running.`,
			failed: `${u.name} did not ${verb.toLowerCase()}. Its log says why.`,
			onDone: () => {
				u.state = verb === 'Stop' ? 'Stopped' : 'Running';
				if (u.memory === '0 MB' && verb !== 'Stop') u.memory = '4 MB';
			},
			onFail: () => (u.state = 'Failed')
		});
	}
	const menu = (u: Unit): MenuEntry[] => [
		...(u.state === 'Running' ? [] : [{ label: 'Start', onpick: () => void act(u, 'Start') }]),
		...(u.state === 'Running' && !u.keep ? [{ label: 'Stop', onpick: () => void act(u, 'Stop') }] : []),
		...(u.state !== 'Stopped' ? [{ label: 'Restart', onpick: () => void act(u, 'Restart') }] : []),
		'separator',
		{ label: 'View log', onpick: () => void goto(`${serverPath(name)}/logs?unit=${u.unit}`) }
	];
</script>

<svelte:head><title>Services · {server} · ServerDock</title></svelte:head>

<div class="tools">
	<label class="sr" for="unit-q">Search services</label>
	<input class="search" id="unit-q" type="search" placeholder="Search services" bind:value={query} autocomplete="off" spellcheck="false" />
	<ul class="chips" role="list" aria-label="Show">
		{#each FILTERS as [id, label, test] (id)}
			<li><button type="button" class="chip" aria-pressed={show === id} onclick={() => (show = id)}>{label} <span class="n">{units.list.filter(test).length}</span></button></li>
		{/each}
	</ul>
</div>

<Card id="units" title="System services" landmark={false}>
	<ResponsiveTable
		caption="System services"
		hideCaption
		cardsWhenTight
		columns={[
			{ key: 'name', label: 'Service' },
			{ key: 'state', label: 'State' },
			{ key: 'memory', label: 'Memory' },
			{ key: 'boot', label: 'Starts at boot' },
			{ key: 'act', label: 'Actions' }
		]}
		{rows}
		rowKey={(u) => u.unit}
		rowLabel={(u) => u.name}
		empty="No service matches."
	>
		{#snippet cell(u, key)}
			{#if key === 'name'}
				<span class="unit"><b>{u.name}</b><span class="small">{u.about}</span>{#if u.keep}<span class="small keep">{u.keep}</span>{/if}</span>
			{:else if key === 'state'}
				{#if u.state === 'Running'}<Badge icon="ok" word="Running" />{:else if u.state === 'Failed'}<Badge icon="error" word="Failed" tone="strong" />{:else}<Badge symbol="○" word="Stopped" tone="dashed" />{/if}
			{:else if key === 'memory'}{#if u.state === 'Running'}<span class="nw">{u.memory}</span>{:else}<span aria-hidden="true">–</span><span class="sr">None</span>{/if}
			{:else if key === 'boot'}{u.boot ? 'Yes' : 'No'}
			{:else}<MenuButton compact label="Actions for {u.name}" items={menu(u)} />{/if}
		{/snippet}
	</ResponsiveTable>
</Card>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.tools {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	.unit {
		display: block;
		font-weight: 400;
	}
	.keep {
		color: var(--muted);
	}
</style>
