<script lang="ts">
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';
	import { bytes, utcDate } from '../../../../lib/docker';

	const data = useDocker();
	const inv = $derived(data.inv!);
	let cacheBtn: HTMLButtonElement | undefined = $state();
</script>

<DockerPane
	id="images"
	noun="images"
	columns={[
		{ key: 'image', label: 'Image' },
		{ key: 'size', label: 'Size' },
		{ key: 'used', label: 'Used by' },
		{ key: 'created', label: 'Created' },
		{ key: 'managed', label: 'Managed by' }
	]}
	all={inv.images}
	info={inv.images_info}
	rowKey={(i) => i.id}
	text={(i) => [i.id, ...i.tags]}
	managed={(i) => i.managed}
	placeholder="Tag or id"
	count={inv.cleanup.images}
	review="Review unused images"
	reviewKind="images"
	clean="unused images are not ServerDock's."
	footnote="Sizes are Docker's; layers shared with other images are kept, so what a clean-up frees is an estimate. An image ServerDock pulled is never offered for clean-up here."
>
	{#snippet extra()}
		<span class="dk-sep"><b>Docker's build cache</b> is separate from ServerDock's own.</span>
		<button type="button" bind:this={cacheBtn} onclick={() => data.openPrune('build_cache', cacheBtn ?? null)}>Review Docker's build cache</button>
	{/snippet}
	{#snippet cell(i, key)}
		{#if key === 'image'}
			{#if i.tags.length === 0}Untagged<small>{i.id.slice(0, 19)}</small>{:else}<code>{i.tags[0]}</code>{#if i.tags.length > 1 || i.tags_more}<small>and {i.tags.length - 1 + (i.tags_more ?? 0)} more tags</small>{/if}{/if}
		{:else if key === 'size'}
			{bytes(i.size)}
		{:else if key === 'used'}
			<UsedBy u={i.used_by} />
		{:else if key === 'created'}
			{utcDate(i.created)}
		{:else}
			<ManagedCell m={i.managed} />
		{/if}
	{/snippet}
</DockerPane>
