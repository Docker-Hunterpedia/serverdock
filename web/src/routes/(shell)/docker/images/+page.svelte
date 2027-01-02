<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';
	import { bytes, utcDate } from '../../../../lib/docker';

	const data = useDocker();
	const inv = $derived(data.inv!);
</script>

<DockerPane
	id="images"
	noun="images"
	columns={[
		{ key: 'image', label: 'Image' },
		{ key: 'size', label: 'Size', phone: 'row' },
		{ key: 'used', label: 'Used by', phone: 'row' },
		{ key: 'created', label: 'Created', phone: 'row' },
		{ key: 'managed', label: 'Managed by', phone: 'detail' }
	]}
	all={inv.images}
	info={inv.images_info}
	rowKey={(i) => i.id}
	text={(i) => [i.id, ...i.tags]}
	managed={(i) => i.managed}
	placeholder="Tag or id"
	footnote="Sizes are Docker's; layers shared with other images are kept, so what a clean-up frees is an estimate. An image ServerDock pulled is never offered for clean-up here."
>
	{#snippet phone(i)}
		<Line facts={[bytes(i.size), `created ${utcDate(i.created)}`, i.tags.length === 0 ? i.id.slice(0, 19) : i.tags.length > 1 || i.tags_more ? `and ${i.tags.length - 1 + (i.tags_more ?? 0)} more tags` : '']}>
			{#snippet name()}{#if i.tags.length === 0}Untagged{:else}<code>{i.tags[0]}</code>{/if}{/snippet}
			{#snippet note()}<p>Used by: <UsedBy u={i.used_by} /></p><p><ManagedCell m={i.managed} /></p>{/snippet}
		</Line>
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
