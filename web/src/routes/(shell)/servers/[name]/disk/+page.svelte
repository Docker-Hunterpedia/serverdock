<script lang="ts">
	// PREVIEW (phase 3): what fills the disk and what can be freed.
	import { page } from '$app/state';
	import Card from '../../../../../lib/Card.svelte';
	import FreeSpace from '../../../../../lib/preview/FreeSpace.svelte';
	import { DISK_GB, FOLDERS, KEPT, free, freeTotal, sizeOf } from '../../../../../lib/preview/disk.svelte';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let space: FreeSpace | undefined = $state();

	const parts = $derived.by(() => {
		const list = [...KEPT, { name: 'Can be freed', gb: freeTotal() / 1024 }];
		let x = 0;
		return list.map((p, i) => {
			const w = (p.gb / DISK_GB) * 100;
			const part = { ...p, x, w, cls: `p${i}` };
			x += w;
			return part;
		});
	});
	const used = $derived(parts.reduce((a, p) => a + p.gb, 0));
	const gb = (v: number) => `${v.toFixed(1)} GB`;
</script>

<svelte:head><title>Disk · {server} · ServerDock</title></svelte:head>

<div class="stack">
	<Card id="use" title="What uses the disk" landmark={false}>
		<p class="big"><span class="pct">{Math.round((used / DISK_GB) * 100)} % used</span> <span class="rest">{gb(DISK_GB - used)} free of {DISK_GB} GB</span></p>
		<svg class="bar" role="img" aria-label={parts.map((p) => `${p.name} ${gb(p.gb)}`).join(', ')} width="100%" height="16">
			{#each parts as p (p.name)}<rect class={p.cls} x="{p.x}%" y="0" width="{p.w}%" height="16" />{/each}
		</svg>
		<ul class="legend" role="list">
			{#each parts as p (p.name)}<li><svg class="k" width="14" height="14" aria-hidden="true"><rect class={p.cls} width="14" height="14" rx="3" /></svg>{p.name} <b>{gb(p.gb)}</b></li>{/each}
		</ul>
	</Card>
</div>

<div class="duo">
	<Card id="free" title="Free space" landmark={false}>
		{#snippet actions()}
			{#if freeTotal() > 0}<button type="button" class="primary" onclick={() => space?.clean()}>Clean all, {sizeOf(freeTotal())}</button>{/if}
		{/snippet}
		<ul class="items" role="list">
			{#each free.items as i (i.id)}
				<li>
					<span class="what"><b>{i.label}</b><span class="small">{i.detail}</span></span>
					<span class="size">{sizeOf(i.mb)}</span>
					<button type="button" onclick={() => space?.clean(i.id)} disabled={i.mb === 0}>Free<span class="sr"> {i.label.toLowerCase()}</span></button>
				</li>
			{/each}
		</ul>
		<p class="hint safe">Volumes and databases are never removed here.</p>
	</Card>

	<Card id="folders" title="Largest folders of apps" landmark={false}>
		<ul class="items two" role="list">
			{#each FOLDERS as f (f.path)}
				<li>
					<span class="what"><b>{f.app}</b><span class="small"><code>{f.path}</code></span></span>
					<span class="size">{f.size}</span>
				</li>
			{/each}
		</ul>
	</Card>
</div>

<FreeSpace bind:this={space} {server} />

<style>
	.big {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 1rem;
		margin: 0 0 0.75rem;
	}
	.pct {
		font-size: 1.375rem;
		font-weight: 600;
		letter-spacing: -0.03em;
	}
	.rest {
		color: var(--muted);
	}
	.bar {
		display: block;
		border: 1px solid var(--field);
		border-radius: 0.375rem;
	}
	.bar rect {
		stroke: var(--surface);
		stroke-width: 2;
	}
	.p0 {
		fill: var(--text);
	}
	.p1 {
		fill: var(--muted);
	}
	.p2 {
		fill: var(--field);
	}
	.p3 {
		fill: var(--accent-mark);
	}
	.legend {
		display: flex;
		flex-wrap: wrap;
		gap: 0.375rem 1.25rem;
		margin: 0.75rem 0 0;
		padding: 0;
		list-style: none;
	}
	.legend li {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.items {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.items li {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto auto;
		align-items: center;
		gap: 0.875rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	.items.two li {
		grid-template-columns: minmax(0, 1fr) auto;
	}
	.items li:first-child {
		padding-top: 0;
	}
	.items li:last-child {
		border-bottom: 0;
	}
	.size {
		font-weight: 600;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.safe {
		margin: 0.75rem 0 0;
	}
</style>
