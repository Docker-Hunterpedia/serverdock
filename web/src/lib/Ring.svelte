<script lang="ts">
	// A usage bar (plan 0017 D6, redrawn 2026-12): inline SVG with presentation attributes only (the CSP forbids inline
	// styles). The picture is named by its label, which says the whole reading once; the rest is ordinary text. A threshold is
	// a word and a taller bar, never a colour (the icon and "High" are hidden from screen readers because the label already
	// ends in ", high").
	import StatusIcon from './StatusIcon.svelte';
	import type { Ring } from './overview';
	let { ring }: { ring: Ring } = $props();
	const centre = $derived(ring.unknown ? '◌' : ring.pct === undefined ? '—' : `${ring.pct}%`);
</script>

<div class="ring" data-ring={ring.key}>
	<div class="top">
		<h3>{ring.name}</h3>
		{#if ring.high}<span class="hi" aria-hidden="true"><StatusIcon name="high" /> High</span>{/if}
		<span class="pct" aria-hidden="true">{centre}</span>
	</div>
	<svg class={{ high: ring.high }} viewBox="0 0 100 1" preserveAspectRatio="none" role="img" aria-label={ring.label}>
		<rect class="track" width="100" height="1" />
		{#if ring.pct !== undefined}<rect class="arc" width={Math.min(ring.pct, 100)} height="1" />{/if}
	</svg>
	<p>
		{#if ring.value}<span class="rv">{ring.value}</span>{/if}
		{#if ring.note}<span>{ring.note}</span>{/if}
		{#if ring.note2}<span>{ring.note2}</span>{/if}
	</p>
</div>

<style>
	.ring {
		padding: 1rem 1.25rem;
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		min-width: 0;
	}
	.top {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 0.5rem;
	}
	h3 {
		margin: 0;
		font-size: 0.8125rem;
		font-weight: 550;
		color: var(--muted);
	}
	.pct {
		margin-left: auto;
		font-size: 1.125rem;
		font-weight: 650;
	}
	.hi {
		font-size: 0.8125rem;
		font-weight: 700;
	}
	svg[role='img'] {
		display: block;
		width: 100%;
		height: 0.5rem;
		margin: 0.5rem 0 0.625rem;
		border-radius: 0.25rem;
	}
	svg.high {
		height: 0.875rem;
	}
	.track {
		fill: var(--surface-2);
	}
	.arc {
		fill: var(--accent-mark);
	}
	p {
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.75rem;
		margin: 0;
		font-size: 0.8125rem;
		color: var(--faint);
	}
	.rv {
		color: var(--text);
	}
	@media (forced-colors: active) {
		svg[role='img'] {
			border: 1px solid CanvasText;
		}
		.track {
			fill: Canvas;
		}
		.arc {
			fill: CanvasText;
		}
	}
</style>
