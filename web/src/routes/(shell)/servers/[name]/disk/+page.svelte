<script lang="ts">
	// What fills the server's disk and what can be freed (plan 0049 S6). A size that is not known is said to be not known.
	import { onDestroy } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { rowOf, subtotal, usedPercent } from '../../../../../lib/diskuse';
	import { readInventory, readVolumeSizes } from '../../../../../lib/docker';
	import FreeSpace from '../../../../../lib/host/FreeSpace.svelte';
	import { canFree, free, freeable, freeSize, freeTotal, readFree } from '../../../../../lib/host/freespace.svelte';
	import { sizeOf } from '../../../../../lib/host/jobs';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { loadErrorMessage } from '../../../../../lib/services';

	let space: FreeSpace | undefined = $state();
	let folders: { app: string; name: string; size: number }[] | undefined = $state();
	let foldersError = $state('');
	const ctrl = new AbortController();
	onDestroy(() => ctrl.abort());

	const d = $derived(free.disk);
	const known = (n: number | null | undefined): n is number => typeof n === 'number' && n > 0;
	const sum = (keys: string[]) => (d ? keys.map((k) => rowOf(d, k)?.bytes).filter(known).reduce((a, b) => a + b, 0) : 0);
	const parts = $derived.by(() => {
		const fs = d?.disk;
		if (!d || !fs) return [];
		const apps = sum(['app_images_kept', 'app_volumes']);
		const dock = sum(['data']);
		const can = Math.min(freeTotal(), fs.used_bytes);
		// What is left of the used space: the system and everything nobody measured.
		const rest = Math.max(0, fs.used_bytes - apps - dock - can);
		let x = 0;
		return [
			{ name: 'Apps and their data', n: apps },
			{ name: 'ServerDock and its backups', n: dock },
			{ name: 'System and everything else', n: rest },
			{ name: 'Can be freed', n: can }
		].map((p, i) => {
			const w = Math.min(100 - x, (p.n / fs.total_bytes) * 100);
			const part = { ...p, x, w, cls: `p${i}` };
			x += w;
			return part;
		});
	});
	const appsTotal = $derived(d ? subtotal(['app_images_kept', 'app_volumes'].map((k) => rowOf(d, k) ?? {})) : '');

	/** Docker measures one thing at a time, so the folders are read after the rest. */
	async function readFolders() {
		try {
			const [inv, sizes] = [await readInventory(false, '', ctrl.signal), await readVolumeSizes('', ctrl.signal)];
			const size = new Map(sizes.volumes.filter((v) => v.size_known).map((v) => [v.name, v.size ?? 0]));
			folders = inv.volumes
				.filter((v) => v.managed.links?.length && size.has(v.name))
				.map((v) => ({ app: v.managed.links!.map((l) => `${l.project}/${l.service}`).join(', '), name: v.name, size: size.get(v.name)! }))
				.sort((a, b) => b.size - a.size)
				.slice(0, 8);
			foldersError = '';
		} catch (e) {
			if (!ctrl.signal.aborted) foldersError = (await loadErrorMessage(e)) ?? '';
		}
	}
	let first = true;
	$effect(() => {
		if ((!srv.jobs && !srv.jobsError) || !first) return;
		first = false;
		void readFree(ctrl.signal).then(() => (ctrl.signal.aborted ? undefined : readFolders()));
	});
</script>

<svelte:head><title>Disk · This server · ServerDock</title></svelte:head>

{#if free.settings?.disk_full}
	<div class="full" role="alert">
		<p><StatusIcon name="error" /> <b>The disk is full.</b> Cleaning from here may not work. If it does not, run on the server:</p>
		<ul>{#each free.settings.clean_commands as c (c)}<li><code>{c}</code></li>{/each}</ul>
	</div>
{/if}

<div class="stack">
	<Card id="use" title="What uses the disk" landmark={false}>
		{#if d?.disk}
			<p class="big"><span class="pct">{usedPercent(d.disk)} % used</span> <span class="rest">{sizeOf(d.disk.free_bytes)} free of {sizeOf(d.disk.total_bytes)}</span></p>
			<svg class="bar" role="img" aria-label={parts.map((p) => `${p.name} ${sizeOf(p.n)}`).join(', ')} width="100%" height="16">
				{#each parts as p (p.name)}<rect class={p.cls} x="{p.x}%" y="0" width="{p.w}%" height="16" />{/each}
			</svg>
			<ul class="legend" role="list">
				{#each parts as p (p.name)}<li><svg class="k" width="14" height="14" aria-hidden="true"><rect class={p.cls} width="14" height="14" rx="3" /></svg>{p.name} <b>{sizeOf(p.n)}</b></li>{/each}
			</ul>
			{#if /^at least/.test(appsTotal)}<p class="hint">Not every app folder could be measured, so apps use {appsTotal}. What is not known counts as everything else.</p>{/if}
		{:else if free.reading || !d}<p class="note" role="status">{free.reading ? 'Measuring…' : 'The disk could not be measured.'}</p>
		{:else}<p class="note">The size of the disk could not be read.</p>{/if}
	</Card>
</div>

<div class="duo">
	<Card id="free" title="Free space" landmark={false}>
		{#snippet actions()}
			{#if !free.reading && freeable().length}<button type="button" class="primary" onclick={() => space?.clean()}>Clean all, up to {sizeOf(freeTotal())}</button>{/if}
		{/snippet}
		<ul class="items" role="list">
			{#each free.items as i (i.id)}
				<li>
					<span class="what"><b>{i.label}</b><span class="small">{i.detail}{#if i.why && i.bytes !== 0}{' '}<span id="why-{i.id}">{i.why}</span>{/if}</span></span>
					<span class="size">{freeSize(i)}</span>
					<button type="button" onclick={() => space?.clean(i.id)} disabled={!canFree(i)} aria-describedby={i.why && i.bytes !== 0 ? `why-${i.id}` : undefined}>Free<span class="sr"> {i.label.toLowerCase()}</span></button>
				</li>
			{/each}
		</ul>
		<p class="hint safe">Volumes and databases are never removed here. <a href="/settings/housekeeping">Automatic cleanup and every size</a></p>
	</Card>

	<Card id="folders" title="Largest folders of apps" landmark={false}>
		{#if folders?.length}
			<ul class="items two" role="list">
				{#each folders as f (f.name)}
					<li>
						<span class="what"><b>{f.app}</b><span class="small"><code>{f.name}</code></span></span>
						<span class="size">{sizeOf(f.size)}</span>
					</li>
				{/each}
			</ul>
		{:else if folders}<p class="note">No app keeps data in a folder of its own.</p>
		{:else if foldersError}<p role="alert"><StatusIcon name="error" /> {foldersError}</p>
		{:else}<p class="note">Measuring… With large folders this can take minutes.</p>{/if}
	</Card>
</div>

<FreeSpace bind:this={space} />

<style>
	.full {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--red);
		border-radius: 0.75rem;
	}
	.full p,
	.full ul {
		margin: 0;
	}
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
	/* Forced colours paint every part alike: the list alone says it. */
	@media (forced-colors: active) {
		.bar,
		.k {
			display: none;
		}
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
		overflow-wrap: anywhere;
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
	.what .small {
		display: block;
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
