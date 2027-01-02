<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import ServerNetworks from '../../../../lib/networks/ServerNetworks.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';

	const docker = useDocker();
	const inv = $derived(docker.inv!);
</script>


<DockerPane
	id="networks"
	noun="networks"
	columns={[
		{ key: 'name', label: 'Name' },
		{ key: 'driver', label: 'Driver', phone: 'row' },
		{ key: 'used', label: 'Used by', phone: 'row' },
		{ key: 'managed', label: 'Managed by', phone: 'detail' }
	]}
	all={inv.networks}
	info={inv.networks_info}
	rowKey={(x) => x.id}
	text={(x) => [x.name, x.driver]}
	managed={(x) => x.managed}
	placeholder="Name or driver"
	footnote="Docker's own networks (bridge, host, none) are never offered for clean-up, and neither are networks of ServerDock's projects."
>
	{#snippet phone(x)}
		<Line facts={[x.driver, x.scope, x.internal && 'internal']}>
			{#snippet name()}<code>{x.name}</code>{/snippet}
			{#snippet note()}<p>Used by: <UsedBy u={x.used_by} /></p><p><ManagedCell m={x.managed} /></p>{/snippet}
		</Line>
	{/snippet}
	{#snippet cell(x, key)}
		{#if key === 'name'}
			<code>{x.name}</code>{#if x.internal}<small>internal</small>{/if}
		{:else if key === 'driver'}
			{x.driver}{#if x.scope}<small>{x.scope}</small>{/if}
		{:else if key === 'used'}
			<UsedBy u={x.used_by} />
		{:else}
			<ManagedCell m={x.managed} />
		{/if}
	{/snippet}
</DockerPane>

<!-- After the list: the tabs stay on the first row, as on the other three. -->
<div class="made">{#key docker.server}<ServerNetworks server={docker.server} />{/key}</div>

<style>
	.made {
		margin-top: 0.875rem;
	}
</style>
