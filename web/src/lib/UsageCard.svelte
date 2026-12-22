<script lang="ts">
	// The service's CPU and memory (plan 0011, M8): metrics.service, read on open and on
	// Refresh only (no polling: the server's collector already samples every 15 s).
	// Unknown is never shown as 0. The small charts are decoration: the figures are text.
	import { onMount } from 'svelte';
	import Card from './Card.svelte';
	import { ApiError, runAction } from './api';

	type MetricPoint = { t: string; cpu_pct: number | null; mem_bytes: number | null };
	type Metrics = { service: string; range: string; step_s: number; collected: boolean; points: MetricPoint[]; latest?: MetricPoint; mem_limit_bytes?: number; note?: string };
	let { service }: { service: string } = $props();

	const RANGES = [
		{ id: '1h', label: 'Last hour' },
		{ id: '24h', label: 'Last 24 hours' },
		{ id: '30d', label: 'Last 30 days' }
	];
	let range = $state('1h');
	let data: Metrics | undefined = $state();
	let error = $state('');
	let busy = $state(false);
	let status = $state('');
	const rangeLabel = (id: string) => RANGES.find((r) => r.id === id)?.label.toLowerCase() ?? id;

	async function load() {
		busy = true;
		error = '';
		status = 'Reading usage…';
		try {
			data = await runAction<Metrics>('metrics.service', { service, range });
			status = `Usage updated for ${rangeLabel(data.range)}.`;
		} catch (e) {
			status = '';
			if (!(e instanceof ApiError)) throw e;
			error = e.code === 'network' ? 'Could not reach the server.' : e.message;
		} finally {
			busy = false;
		}
	}
	onMount(load);
	function pick(id: string) {
		if (id === range) return;
		range = id;
		void load();
	}

	function mib(b: number | null | undefined): string {
		if (b === null || b === undefined) return 'unknown';
		const m = b / (1 << 20);
		return m >= 1024 ? `${(m / 1024).toFixed(1)} GiB` : `${Math.round(m)} MiB`;
	}
	function pct(v: number | null | undefined): string {
		return v === null || v === undefined ? 'unknown' : `${v.toFixed(1)} %`;
	}
	function stats(vals: (number | null)[]) {
		const known = vals.filter((v): v is number => v !== null);
		if (!known.length) return undefined;
		return { min: Math.min(...known), max: Math.max(...known), avg: known.reduce((a, b) => a + b, 0) / known.length };
	}
	const cpuStats = $derived(data ? stats(data.points.map((p) => p.cpu_pct)) : undefined);
	const memStats = $derived(data ? stats(data.points.map((p) => p.mem_bytes)) : undefined);

	/** A polyline for the known points; gaps (unknown) break the line. */
	function path(vals: (number | null)[]): string {
		const max = Math.max(1, ...vals.filter((v): v is number => v !== null));
		const n = Math.max(1, vals.length - 1);
		let d = '';
		let pen = false;
		vals.forEach((v, i) => {
			if (v === null) {
				pen = false;
				return;
			}
			const x = (i / n) * 100;
			const y = 30 - (v / max) * 28;
			d += `${pen ? 'L' : 'M'}${x.toFixed(2)} ${y.toFixed(2)} `;
			pen = true;
		});
		return d;
	}
</script>

<Card id="usage" title="Usage" testid="usage-card">
	{#snippet actions()}
		<button type="button" onclick={load} aria-disabled={busy ? 'true' : undefined}>Reload usage</button>
	{/snippet}
	<div class="ranges" role="group" aria-label="Period">
		{#each RANGES as r (r.id)}
			<button type="button" aria-pressed={range === r.id} onclick={() => pick(r.id)}>{#if range === r.id}<span class="mark" aria-hidden="true">●</span>{/if}{r.label}</button>
		{/each}
	</div>
	<p role="status" class="small" data-testid="usage-status">{status}</p>
	{#if error}
		<p class="note"><span aria-hidden="true">◌</span> Usage unknown: {error}</p>
	{:else if !data}
		<p class="note">Loading usage…</p>
	{:else}
		<dl class="now">
			<div><dt>CPU now</dt><dd>{pct(data.latest?.cpu_pct)}{' '}<span class="hint">of one core</span></dd></div>
			<div>
				<dt>Memory now</dt>
				<dd>{mib(data.latest?.mem_bytes)}{#if data.mem_limit_bytes}{' '}<span class="hint">of {mib(data.mem_limit_bytes)} limit</span>{/if}</dd>
			</div>
		</dl>
		{#if data.points.length}
			<div class="charts">
				<figure>
					<svg viewBox="0 0 100 32" preserveAspectRatio="none" aria-hidden="true" focusable="false"><path d={path(data.points.map((p) => p.cpu_pct))} /></svg>
					<figcaption>CPU, {RANGES.find((r) => r.id === data!.range)?.label.toLowerCase()}: {cpuStats ? `lowest ${pct(cpuStats.min)}, average ${pct(cpuStats.avg)}, highest ${pct(cpuStats.max)}` : 'unknown'}</figcaption>
				</figure>
				<figure>
					<svg viewBox="0 0 100 32" preserveAspectRatio="none" aria-hidden="true" focusable="false"><path d={path(data.points.map((p) => p.mem_bytes))} /></svg>
					<figcaption>Memory: {memStats ? `lowest ${mib(memStats.min)}, average ${mib(memStats.avg)}, highest ${mib(memStats.max)}` : 'unknown'}</figcaption>
				</figure>
			</div>
		{/if}
		{#if data.note}<p class="note">{data.note}</p>{/if}
	{/if}
</Card>

<style>
	.ranges {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin: 0 0 0.75rem;
	}
	/* Svelte trims a space at the edge of an {#if}: a margin keeps the mark apart from the words. */
	.mark {
		margin-inline-end: 0.4em;
	}
	.ranges button[aria-pressed='true'] {
		font-weight: 650;
		background: var(--surface-2);
		border-color: var(--text);
	}
	.now {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: 0.5rem 1.5rem;
		margin: 0 0 0.75rem;
	}
	.now dt {
		color: var(--muted);
	}
	.now dd {
		margin: 0;
		font-size: 1.25rem;
		font-weight: 600;
	}
	.now .hint {
		font-size: 1rem;
		font-weight: 400;
	}
	.charts {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
		gap: 1rem;
	}
	figure {
		margin: 0;
	}
	svg {
		display: block;
		width: 100%;
		height: 3rem;
		border-bottom: 1px solid var(--field);
	}
	path {
		fill: none;
		stroke: currentColor;
		stroke-width: 1.5;
		vector-effect: non-scaling-stroke;
	}
	figcaption {
		margin-top: 0.25rem;
		color: var(--muted);
		overflow-wrap: anywhere;
	}
	.note {
		color: var(--muted);
	}
</style>
