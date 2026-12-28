<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// "Disk use" (plan 0019 D8, D9): what fills the disk that holds ServerDock's data, in three groups by what you can
	// do: what ServerDock can free (with its two buttons), ServerDock's own data that is kept, and what is not
	// ServerDock's (shown only, with the command to check it yourself). Read when the page opens and by Refresh; the
	// server keeps an answer for 60 seconds, nothing here polls. A figure that could not be read is never 0.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError } from './api';
	import { arriveAt } from './arrive';
	import { loadErrorMessage } from './services';
	import Card from './Card.svelte';
	import {
		HIGH_PERCENT,
		OTHER_CHECK,
		ROWS,
		barWidths,
		getDiskUse,
		rowOf,
		sizeWords,
		subtotal,
		unknownDetail,
		usedPercent,
		type DiskRow,
		type DiskUse,
		type Group,
		type RowSpec
	} from './diskuse';
	import { sizeText } from './observe';
	import { absolute } from './time';

	type Props = {
		/** The enrolled server whose disk is shown; empty for this one. */
		server: string;
		/** Say whose disk was read also for this server: another one was shown before. */
		named?: boolean;
		/** Clean up now is offered only when the image preview could be read. */
		canClean: boolean;
		busy: boolean;
		oncleanup: () => void;
		onempty: (bytes: number | undefined) => void;
		/** The disk's used percentage (undefined while unknown): the cleanup card points here from 80 %. */
		usedPct?: number;
	};
	let { server, named = false, canClean, busy, oncleanup, onempty, usedPct = $bindable() }: Props = $props();

	let data: DiskUse | undefined = $state();
	let error: string | null = $state(null);
	let loading = $state(true);
	/** What the status region says: the loading words only once a read takes about a second, then the result. */
	let said = $state('');
	let ctrl: AbortController | undefined;
	const uid = $props.id();

	/** Reads again; true when the read worked (the page says "Disk use was read again" only then). */
	export async function reload(): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		const first = !data;
		const slow = setTimeout(() => (said = 'Reading disk use…'), 1000);
		try {
			data = await getDiskUse(server, c.signal);
			if (c !== ctrl) return false;
			error = null;
			const whose = server || named ? ` of ${server || 'this server'}` : '';
			said = first ? `Disk use${whose} read.` : `Disk use${whose} read again.`;
			usedPct = data.disk ? usedPercent(data.disk) : undefined;
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			const msg = e instanceof ApiError && e.status === 404 ? 'Docker is not available to ServerDock here.' : await loadErrorMessage(e);
			if (msg !== undefined) {
				error = msg;
				said = `Disk use could not be read. ${msg}`;
			}
			usedPct = undefined;
			return false;
		} finally {
			clearTimeout(slow);
			if (c === ctrl) loading = false;
		}
	}
	onMount(() => {
		void reload();
		arriveAt('disk-use');
	});
	onDestroy(() => ctrl?.abort());

	type Line = { spec: RowSpec; row: DiskRow | undefined; child: DiskRow | undefined };
	const lines = $derived(
		data
			? ROWS.map((spec) => ({ spec, row: rowOf(data!, spec.key), child: spec.child ? rowOf(data!, spec.child) : undefined }) as Line)
			: []
	);
	const here = (g: Group) => lines.filter((l) => l.spec.group === g && !l.row?.on_other_disk);
	const elsewhere = $derived(lines.filter((l) => l.row?.on_other_disk));
	const free = $derived(here('free'));
	const kept = $derived(here('kept'));
	const foreign = $derived(here('foreign'));
	const other = $derived(data?.other);
	/** What a free row can free: its reclaimable figure (the build cache, the old images). */
	const freeItems = $derived(free.map((l) => (l.row ? { bytes: l.row.reclaimable ?? l.row.bytes, at_least: l.row.at_least, unknown_reason: l.row.unknown_reason } : { bytes: undefined })));
	const keptItems = $derived(kept.map((l) => l.row ?? { bytes: undefined }));
	const foreignItems = $derived([...foreign.map((l) => l.row ?? { bytes: undefined }), ...(other ? [{ bytes: other.bytes, at_most: other.at_most }] : [])]);
	const elsewhereItems = $derived(elsewhere.map((l) => l.row!));

	const fs = $derived(data?.disk);
	const pct = $derived(fs ? usedPercent(fs) : undefined);
	const sum = (items: { bytes?: number | null }[]) => items.reduce((a, i) => a + (typeof i.bytes === 'number' && i.bytes > 0 ? i.bytes : 0), 0);
	const bar = $derived(fs ? barWidths(fs, sum(freeItems), sum(keptItems), sum(foreignItems)) : undefined);
	const barLabel = $derived(
		fs
			? `Disk holding ServerDock's data: ${subtotal(freeItems)} ServerDock can free, ${subtotal(keptItems)} ServerDock's own data kept, ${subtotal(foreignItems)} not ServerDock's, ${sizeText(fs.free_bytes)} free.`
			: ''
	);

	const detailOf = (l: Line): string => {
		const parts: string[] = [];
		const r = l.row;
		const why = unknownDetail(r);
		if (why) parts.push(why);
		if (r?.unknown_volumes) parts.push(`${r.unknown_volumes} ${r.unknown_volumes === 1 ? 'volume does' : 'volumes do'} not report a size`);
		const c = l.child;
		if (c && typeof c.bytes === 'number') {
			const s = sizeWords(c);
			if (l.spec.key === 'data') parts.push(`Includes state backups, ${s}`);
			else if (l.spec.key === 'other_images') parts.push(`${s} not used by any container`);
			else if (l.spec.key === 'other_volumes') parts.push(`${s} not used by a container`);
			else if (l.spec.key === 'containers') parts.push(`${s} in stopped containers`);
			else if (l.spec.key === 'docker_build_cache') parts.push(`${s} reclaimable`);
		}
		if (l.spec.detail && !(l.spec.action === 'cache' && typeof r?.bytes === 'number' && r.bytes === 0)) parts.push(l.spec.detail);
		if (l.spec.action === 'cache' && typeof r?.bytes === 'number' && r.bytes === 0) parts.push('There is no build cache to empty.');
		if (r?.note) parts.push(r.note);
		return parts.join(' · ');
	};
	const otherDetail = $derived(
		[other ? unknownDetail(other) : '', other?.note ?? '', 'System files, logs, swap file, container logs'].filter(Boolean).join(' · ')
	);
</script>

<Card id="disk-use" title="Disk use" testid="disk-use" subpage>
	{#snippet actions()}
		{#if data}<span class="read">Read {absolute(data.sampled_at)}</span>{/if}
		<button type="button" onclick={() => !loading && reload()} aria-disabled={loading ? 'true' : undefined}>Refresh<span class="sr">{' '}disk use</span></button>
	{/snippet}
	<div role="status" class="sr">{said}</div>
	{#if error && !data}
		<p class="note"><span aria-hidden="true">◌</span> Unknown: disk use could not be read. {error}</p>
	{:else if !data}
		<p class="note">Reading disk use… (this can take a few seconds)</p>
	{:else}
		{#if error}<p class="note"><span aria-hidden="true">◌</span> Unknown: disk use could not be read again, so this is the last answer. {error}</p>{/if}
		{#if fs && bar && pct !== undefined}
			<p class="big" data-testid="disk-top">
				<span class="pct">{pct} % used</span>
				{#if pct >= HIGH_PERCENT}<span class="word"><StatusIcon name="high" /> High</span>{/if}
				<span class="rest"><b>{sizeText(fs.free_bytes)}</b> free of <b>{sizeText(fs.total_bytes)}</b></span>
			</p>
			<svg class="bar" role="img" aria-label={barLabel} width="100%" height="18">
				<defs>
					<pattern id="hatch-{uid}" patternUnits="userSpaceOnUse" width="6" height="6" patternTransform="rotate(45)">
						<rect width="6" height="6" class="hb" />
						<rect width="2" height="6" class="hl" />
					</pattern>
					<pattern id="dots-{uid}" patternUnits="userSpaceOnUse" width="6" height="6">
						<rect width="6" height="6" class="s-other" />
						<circle cx="3" cy="3" r="1.3" class="db" />
					</pattern>
				</defs>
				<rect class="s-free" x="0%" y="0" width="{bar.free}%" height="18" />
				<rect class="s-kept" fill="url(#hatch-{uid})" x="{bar.free}%" y="0" width="{bar.kept}%" height="18" />
				<rect class="s-other" fill="url(#dots-{uid})" x="{bar.free + bar.kept}%" y="0" width="{bar.foreign}%" height="18" />
				<rect class="s-empty" x="{100 - bar.empty}%" y="0" width="{bar.empty}%" height="18" />
			</svg>
			<ul class="legend">
				<li><span class="k s-free" aria-hidden="true"></span>ServerDock can free <b>{subtotal(freeItems)}</b></li>
				<li><span class="k s-kept" aria-hidden="true"></span>ServerDock's data, kept <b>{subtotal(keptItems)}</b></li>
				<li><span class="k s-other" aria-hidden="true"></span>Not ServerDock's <b>{subtotal(foreignItems)}</b></li>
				<li><span class="k s-empty" aria-hidden="true"></span>Free <b>{sizeText(fs.free_bytes)}</b></li>
			</ul>
			{#if fs.reserved_bytes > 0}<p class="gnote">Also {sizeText(fs.reserved_bytes)} is reserved for the system and not counted as free.</p>{/if}
		{:else}
			<p class="note"><span aria-hidden="true">◌</span> {server ? `Not worked out: the size and free space of ${server}'s disk are not read.` : "Not readable: the size of the disk that holds ServerDock's data could not be read."}</p>
		{/if}
		{#if !data.complete}
			<p class="warn" data-testid="disk-incomplete"><StatusIcon name="info" /> Still reading: some figures were not ready in time and are marked ◌ or "at least". Refresh tries again.</p>
		{/if}

		{#snippet row(l: Line)}
			<li class="r" data-row={l.spec.key}>
				<span class="n">{l.spec.name}</span>
				<span class={['z', { unk: typeof l.row?.bytes !== 'number' }]}>{sizeWords(l.row)}</span>
				<span class="a">
					{#if l.spec.action === 'cleanup' && canClean}
						<button type="button" onclick={oncleanup} aria-disabled={busy ? 'true' : undefined}>Clean up now<span class="sr">{' '}(old images)</span></button>
					{:else if l.spec.action === 'cache' && !server && l.row && l.row.bytes !== 0}
						<button type="button" onclick={() => onempty(typeof l.row?.bytes === 'number' ? l.row.bytes : undefined)} aria-disabled={busy ? 'true' : undefined}>Empty build cache</button>
					{/if}
				</span>
				{#if detailOf(l) || l.spec.check}
					<span class="d">{detailOf(l)}{#if l.spec.check}{detailOf(l) ? ' · ' : ''}check: <code>{l.spec.check}</code>{/if}</span>
				{/if}
			</li>
		{/snippet}

		<section class="group" aria-labelledby="g-free-{uid}">
			<div class="gh"><h3 id="g-free-{uid}"><span class="k s-free" aria-hidden="true"></span>ServerDock can free</h3><span class="sub">{subtotal(freeItems)}</span></div>
			<ul class="rows">{#each free as l (l.spec.key)}{@render row(l)}{/each}</ul>
		</section>

		<section class="group" aria-labelledby="g-kept-{uid}">
			<div class="gh"><h3 id="g-kept-{uid}"><span class="k s-kept" aria-hidden="true"></span>ServerDock's own data, kept</h3><span class="sub">{subtotal(keptItems)}</span></div>
			<ul class="rows">{#each kept as l (l.spec.key)}{@render row(l)}{/each}</ul>
		</section>

		<section class="group" aria-labelledby="g-foreign-{uid}">
			<div class="gh"><h3 id="g-foreign-{uid}"><span class="k s-other" aria-hidden="true"></span>Not ServerDock's: shown only</h3><span class="sub">{subtotal(foreignItems)}</span></div>
			<p class="gnote"><b>ServerDock's cleanup never removes these.</b> To look at them, open the <a href={server ? `/docker?server=${encodeURIComponent(server)}` : '/docker'}>Docker page</a>; to check one yourself, run the command on its line.</p>
			<ul class="rows">
				{#each foreign as l (l.spec.key)}{@render row(l)}{/each}
				{#if other}
					<li class="r" data-row="other">
						<span class="n">Other</span>
						<span class={['z', { unk: typeof other.bytes !== 'number' }]}>{sizeWords(other)}</span>
						<span class="a"></span>
						<span class="d">{otherDetail} · check: <code>{OTHER_CHECK}</code></span>
					</li>
				{/if}
			</ul>
		</section>

		{#if elsewhere.length}
			<section class="group" aria-labelledby="g-else-{uid}" data-testid="disk-elsewhere">
				<div class="gh"><h3 id="g-else-{uid}">On another disk (Docker's data root)</h3><span class="sub">{subtotal(elsewhereItems)}</span></div>
				<p class="gnote">Docker keeps its data on a different disk than ServerDock's data, so these are not part of the bar above.</p>
				<ul class="rows">{#each elsewhere as l (l.spec.key)}{@render row(l)}{/each}</ul>
			</section>
		{/if}
	{/if}
</Card>

<style>
	.read {
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.big {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.375rem 1.125rem;
		margin: 0 0 0.625rem;
	}
	.pct {
		font-size: 2.125rem;
		font-weight: 700;
		letter-spacing: -0.02em;
		line-height: 1.1;
		font-variant-numeric: tabular-nums;
	}
	.rest {
		color: var(--muted);
		font-size: 1.0625rem;
		font-variant-numeric: tabular-nums;
	}
	.rest b {
		color: var(--text);
	}
	.word {
		border: 2px solid var(--text);
		border-radius: 999px;
		padding: 0 0.5rem;
		font-size: 0.8125rem;
		font-weight: 700;
	}
	/* The bar is an SVG with percentage attributes (the CSP forbids inline styles). Its meaning is its label and the
	   legend; the three parts differ by fill and pattern, never by colour alone. */
	.bar {
		display: block;
		max-width: 100%;
		border: 1px solid var(--field);
		border-radius: 0.375rem;
		background: var(--surface);
	}
	.bar rect {
		stroke: var(--surface);
		stroke-width: 2;
	}
	.bar .s-free {
		fill: var(--text);
	}
	.bar .s-other {
		fill: var(--faint);
	}
	.bar .s-empty {
		fill: var(--surface);
		stroke: var(--field);
	}
	.bar .hb,
	.bar .db {
		fill: var(--surface);
		stroke: none;
	}
	.bar .hl {
		fill: var(--text);
		stroke: none;
	}
	.legend {
		list-style: none;
		display: flex;
		flex-wrap: wrap;
		gap: 0.375rem 1.375rem;
		margin: 0.625rem 0 0.25rem;
		padding: 0;
		font-size: 0.84375rem;
	}
	.legend li {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.legend b,
	.sub {
		font-variant-numeric: tabular-nums;
	}
	.k {
		display: inline-block;
		width: 0.875rem;
		height: 0.875rem;
		flex: none;
		border: 1px solid var(--field);
		border-radius: 0.1875rem;
	}
	.k.s-free {
		background: var(--text);
	}
	.k.s-kept {
		background: var(--surface) repeating-linear-gradient(45deg, transparent 0 3px, var(--text) 3px 4px);
	}
	.k.s-other {
		background: var(--faint) radial-gradient(var(--surface) 1px, transparent 1.5px) 0 0 / 5px 5px;
	}
	.k.s-empty {
		background: var(--surface);
	}
	.gnote {
		margin: 0.125rem 0 0.25rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.group {
		margin-top: 1.125rem;
		padding-top: 0.625rem;
		border-top: 1px solid var(--line-2);
	}
	.gh {
		display: flex;
		justify-content: space-between;
		align-items: baseline;
		gap: 0.75rem;
	}
	.gh h3 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0;
		font-size: 0.875rem;
	}
	.gh .sub {
		font-size: 0.9375rem;
		font-weight: 700;
	}
	.rows {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.r {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(6rem, auto) minmax(0, 10.5rem);
		gap: 0.125rem 0.875rem;
		align-items: center;
		padding: 0.5625rem 0;
		border-bottom: 1px solid var(--line);
	}
	.r:last-child {
		border-bottom: 0;
	}
	.n {
		font-weight: 500;
	}
	.z {
		text-align: right;
		font-weight: 600;
		font-variant-numeric: tabular-nums;
	}
	.z.unk {
		font-weight: 600;
	}
	.a {
		text-align: right;
	}
	.d {
		grid-column: 1 / -1;
		color: var(--faint);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.d code {
		color: var(--muted);
	}
	@media (max-width: 56.24rem) {
		.r {
			grid-template-columns: minmax(0, 1fr) auto;
		}
		.a {
			grid-column: 1 / -1;
			text-align: left;
		}
		.a:empty {
			display: none;
		}
		.pct {
			font-size: 1.75rem;
		}
	}
	@media (forced-colors: active) {
		.bar rect,
		.k {
			forced-color-adjust: none;
			stroke: CanvasText;
			border: 1px solid CanvasText;
		}
		.bar .s-free,
		.bar .hl {
			fill: CanvasText;
		}
		.bar .s-other,
		.bar .s-empty,
		.bar .hb,
		.bar .db {
			fill: Canvas;
		}
	}
</style>
