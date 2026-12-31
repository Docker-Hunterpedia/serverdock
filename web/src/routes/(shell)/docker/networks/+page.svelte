<script lang="ts">
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import ServerNetworks from '../../../../lib/networks/ServerNetworks.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';

	const docker = useDocker();
	const inv = $derived(docker.inv!);
</script>

{#key docker.server}<ServerNetworks server={docker.server} />{/key}

<DockerPane
	id="networks"
	noun="networks"
	columns={[
		{ key: 'name', label: 'Name' },
		{ key: 'driver', label: 'Driver' },
		{ key: 'used', label: 'Used by' },
		{ key: 'managed', label: 'Managed by' }
	]}
	all={inv.networks}
	info={inv.networks_info}
	rowKey={(x) => x.id}
	text={(x) => [x.name, x.driver]}
	managed={(x) => x.managed}
	placeholder="Name or driver"
	count={inv.cleanup.networks}
	review="Review unused networks"
	reviewKind="networks"
	clean="unused networks are not ServerDock's."
	footnote="Docker's own networks (bridge, host, none) are never offered for clean-up, and neither are networks of ServerDock's projects."
>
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
