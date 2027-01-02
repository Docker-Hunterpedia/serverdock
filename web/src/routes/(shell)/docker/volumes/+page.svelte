<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import { onDestroy } from 'svelte';
	import { ApiError } from '../../../../lib/api';
	import DockerPane from '../../../../lib/DockerPane.svelte';
	import ManagedCell from '../../../../lib/ManagedCell.svelte';
	import UsedBy from '../../../../lib/UsedBy.svelte';
	import { useDocker } from '../../../../lib/dockerdata.svelte';
	import { bytes, readVolumeSizes } from '../../../../lib/docker';

	const data = useDocker();
	const inv = $derived(data.inv!);

	// Sizes are read on request: Docker works them out by walking every volume, which is slow on a big host.
	let sizes: Record<string, { size: number; known: boolean }> | undefined = $state();
	let sizesBusy = $state(false);
	let sizesNote = $state('');
	let ctrl: AbortController | undefined;
	onDestroy(() => ctrl?.abort());
	async function showSizes() {
		if (sizesBusy) return;
		sizesBusy = true;
		sizesNote = 'Reading the sizes from Docker. This can take a while.';
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await readVolumeSizes(data.server, c.signal);
			sizes = Object.fromEntries(out.volumes.map((v) => [v.name, { size: v.size ?? 0, known: v.size_known }]));
			sizesNote = out.truncated ? 'Sizes shown for the first volumes Docker reported; the rest are not known.' : 'Sizes read.';
		} catch (e) {
			if (c.signal.aborted) return;
			sizesNote = e instanceof ApiError ? e.message : 'The sizes could not be read.';
		} finally {
			sizesBusy = false;
		}
	}
	const sizeOf = (name: string) => {
		const s = sizes?.[name];
		return s?.known ? bytes(s.size) : '\u25cc Not known';
	};
</script>

<DockerPane
	id="volumes"
	noun="volumes"
	columns={[
		{ key: 'name', label: 'Name' },
		{ key: 'size', label: 'Size', phone: 'row' },
		{ key: 'used', label: 'Used by', phone: 'row' },
		{ key: 'managed', label: 'Managed by', phone: 'detail' }
	]}
	all={inv.volumes}
	info={inv.volumes_info}
	rowKey={(v) => v.name}
	text={(v) => [v.name]}
	managed={(v) => v.managed}
	placeholder="Volume name"
	footnote="A volume's size is read only when you ask, because Docker walks every volume to work it out. Deleting a volume deletes its data; ServerDock has no backup of a volume it did not create."
>
	{#snippet controls()}
		<button type="button" onclick={showSizes} aria-disabled={sizesBusy ? 'true' : undefined}>{sizes ? 'Read sizes again' : 'Show sizes'}</button>
		<p class="dk-note" role="status">{sizesNote}</p>
	{/snippet}
	{#snippet phone(v)}
		<Line facts={[sizes ? sizeOf(v.name) : 'size not read yet', `driver ${v.driver}`, v.anonymous && 'anonymous', v.not_offered ? `not offered for clean-up: ${v.not_offered}` : '']}>
			{#snippet name()}<code>{v.name}</code>{/snippet}
			{#snippet note()}<p>Used by: <UsedBy u={v.used_by} /></p><p><ManagedCell m={v.managed} /></p>{/snippet}
		</Line>
	{/snippet}
	{#snippet cell(v, key)}
		{#if key === 'name'}
			<code>{v.name}</code>{#if v.anonymous}<small>anonymous</small>{/if}<small>driver: {v.driver}{v.not_offered ? ` · not offered for clean-up: ${v.not_offered}` : ''}</small>
		{:else if key === 'size'}
			{sizes ? sizeOf(v.name) : 'Not read yet'}
		{:else if key === 'used'}
			<UsedBy u={v.used_by} />
		{:else}
			<ManagedCell m={v.managed} />
		{/if}
	{/snippet}
</DockerPane>
