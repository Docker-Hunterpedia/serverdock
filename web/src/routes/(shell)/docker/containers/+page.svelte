<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UseFigure from '../../../../lib/UseFigure.svelte';
	import { containerUse } from '../../../../lib/usage';
	import { useDocker } from '../../../../lib/dockerdata.svelte';
	import { portText, stateBadge, type Container } from '../../../../lib/docker';

	const data = useDocker();
	const inv = $derived(data.inv!);
	let st: 'any' | 'running' | 'stopped' = $state('any');
	const up = (c: Container) => ['running', 'restarting', 'paused'].includes(c.state);
</script>

<DockerPane
	collapse={st === 'any' ? 0 : 1}
	id="containers"
	noun="containers"
	columns={[
		{ key: 'name', label: 'Name and image' },
		{ key: 'state', label: 'State', phone: 'state' },
		...(data.server ? [] : [{ key: 'cpu', label: 'CPU', phone: 'inline' }, { key: 'mem', label: 'Memory', phone: 'inline' }]),
		{ key: 'ports', label: 'Ports', phone: 'row' },
		{ key: 'managed', label: 'Managed by', phone: 'row' }
	]}
	all={inv.containers}
	info={inv.containers_info}
	rowKey={(c) => c.id}
	text={(c) => [c.name, c.image, c.compose_project, c.compose_service]}
	managed={(c) => c.managed}
	keep={(c) => st === 'any' || (st === 'running') === up(c)}
	placeholder="Name, image or Compose project"
	footnote="State is Docker's own status text. CPU and memory are measured for ServerDock's own containers. Containers ServerDock manages link to their service; ServerDock never offers them for clean-up here."
>
	{#snippet controls()}
		<div class="dk-fld"><label for="containers-state">State</label>
			<select id="containers-state" bind:value={st}><option value="any">Any</option><option value="running">Running</option><option value="stopped">Stopped</option></select>
		</div>
	{/snippet}
	{#snippet phone(c)}
		{const b = $derived(stateBadge(c))}
		<Line facts={[c.image, c.status, c.ports.length ? `${portText(c.ports[0])}${c.ports.length > 1 || c.ports_more ? ` and ${c.ports.length - 1 + (c.ports_more ?? 0)} more` : ''}` : '', c.compose_project ? `Compose: ${c.compose_project} / ${c.compose_service ?? ''}` : c.managed.class === 'builder' ? 'started for builds only' : '']}>
			{#snippet name()}{c.name}{/snippet}
			{#snippet badge()}<Badge symbol={b.symbol} icon={b.icon} word={b.word} tone={b.strong ? 'strong' : 'normal'} />{/snippet}
			{#snippet note()}
				{#if !data.server}<span class="use">CPU <UseFigure use={containerUse(data.usage, c.id)} what="cpu" /> Memory <UseFigure use={containerUse(data.usage, c.id)} what="mem" /></span>{/if}
				<p><ManagedCell m={c.managed} /></p>
			{/snippet}
		</Line>
	{/snippet}
	{#snippet cell(c, key)}
		{#if key === 'name'}
			{c.name}<small><code>{c.image}</code></small>{#if c.compose_project || c.managed.class === 'builder'}<small>{c.compose_project ? `Compose: ${c.compose_project} / ${c.compose_service ?? ''}` : 'Started for builds only'}</small>{/if}
		{:else if key === 'state'}
			{const b = $derived(stateBadge(c))}
			<span class="st"><Badge symbol={b.symbol} icon={b.icon} word={b.word} tone={b.strong ? 'strong' : 'normal'} /><small>{c.status}</small></span>
		{:else if key === 'cpu' || key === 'mem'}
			<UseFigure use={containerUse(data.usage, c.id)} what={key} />
		{:else if key === 'ports'}
			{#if c.ports.length === 0}None published{:else}<code>{portText(c.ports[0])}</code>{#if c.ports.length > 1 || c.ports_more}<small>and {c.ports.length - 1 + (c.ports_more ?? 0)} more</small>{/if}{/if}
		{:else}
			<ManagedCell m={c.managed} />
		{/if}
	{/snippet}
</DockerPane>

<style>
	.use {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.375rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.st {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.5rem;
	}
</style>
