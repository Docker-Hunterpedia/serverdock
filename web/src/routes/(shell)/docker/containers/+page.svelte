<script lang="ts">
	import Badge from '../../../../lib/Badge.svelte';
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';
	import { portText, stateBadge, type Container } from '../../../../lib/docker';

	const inv = $derived(useDocker().inv!);
	let st: 'any' | 'running' | 'stopped' = $state('any');
	const up = (c: Container) => ['running', 'restarting', 'paused'].includes(c.state);
</script>

<DockerPane
	id="containers"
	noun="containers"
	columns={[
		{ key: 'name', label: 'Name' },
		{ key: 'state', label: 'State' },
		{ key: 'image', label: 'Image' },
		{ key: 'ports', label: 'Ports' },
		{ key: 'managed', label: 'Managed by' }
	]}
	all={inv.containers}
	info={inv.containers_info}
	rowKey={(c) => c.id}
	text={(c) => [c.name, c.image, c.compose_project, c.compose_service]}
	managed={(c) => c.managed}
	keep={(c) => st === 'any' || (st === 'running') === up(c)}
	placeholder="Name, image or Compose project"
	count={inv.cleanup.containers}
	review="Review stopped containers"
	reviewKind="containers"
	clean="stopped containers are not ServerDock's."
	footnote="State is Docker's own status text. Containers ServerDock manages link to their service; ServerDock never offers them for clean-up here."
>
	{#snippet controls()}
		<div class="dk-fld"><label for="containers-state">State</label>
			<select id="containers-state" bind:value={st}><option value="any">Any</option><option value="running">Running</option><option value="stopped">Stopped</option></select>
		</div>
	{/snippet}
	{#snippet cell(c, key)}
		{#if key === 'name'}
			{c.name}<small>{c.compose_project ? `Compose: ${c.compose_project} / ${c.compose_service ?? ''}` : c.managed.class === 'builder' ? 'Started for builds only' : 'Compose: none'}</small>
		{:else if key === 'state'}
			{const b = $derived(stateBadge(c))}
			<Badge symbol={b.symbol} icon={b.icon} word={b.word} tone={b.strong ? 'strong' : 'normal'} /><small>{c.status}</small>
		{:else if key === 'image'}
			<code>{c.image}</code>
		{:else if key === 'ports'}
			{#if c.ports.length === 0}None published{:else}<code>{portText(c.ports[0])}</code>{#if c.ports.length > 1 || c.ports_more}<small>and {c.ports.length - 1 + (c.ports_more ?? 0)} more</small>{/if}{/if}
		{:else}
			<ManagedCell m={c.managed} />
		{/if}
	{/snippet}
</DockerPane>
