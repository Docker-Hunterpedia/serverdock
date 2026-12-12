<script lang="ts">
	// A usage ring (plan 0017 D6): inline SVG with presentation attributes only (the CSP forbids inline styles). The
	// picture is named by its label, which says the whole reading once; the heading and the text beside it are ordinary
	// text. A threshold is a word and a thicker arc, never a colour (the icon and "High" are hidden from screen readers because
	// the label already ends in ", high").
	import StatusIcon from './StatusIcon.svelte';
	import type { Ring } from './overview';
	let { ring }: { ring: Ring } = $props();
	const centre = $derived(ring.unknown ? '◌' : ring.pct === undefined ? '—' : `${ring.pct}%`);
</script>

<div class="ring" data-ring={ring.key}>
	<svg viewBox="0 0 96 96" width="96" height="96" role="img" aria-label={ring.label}>
		<circle class="track" cx="48" cy="48" r="40" fill="none" stroke-dasharray={ring.unknown ? '4 4' : undefined} />
		{#if ring.pct !== undefined && ring.pct >= 1}
			<circle class="arc" class:high={ring.high} cx="48" cy="48" r="40" fill="none" pathLength="100" stroke-dasharray="{Math.min(ring.pct, 100)} 100" stroke-linecap="round" transform="rotate(-90 48 48)" />
		{/if}
		<text x="48" y="54" text-anchor="middle" font-size="19" font-weight="700" fill="currentColor">{centre}</text>
	</svg>
	<div class="rt">
		<h3>{ring.name}</h3>
		{#if ring.high}<span class="hi" aria-hidden="true"><StatusIcon name="high" /> High</span>{/if}
		{#if ring.value}<span class="rv">{ring.value}</span>{/if}
		{#if ring.note}<span class="rn">{ring.note}</span>{/if}
		{#if ring.note2}<span class="rn">{ring.note2}</span>{/if}
	</div>
</div>

<style>
	.ring {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		align-content: flex-start;
		gap: 0.5rem 1rem;
		padding: 1.125rem;
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.875rem;
		min-width: 0;
	}
	svg {
		flex: none;
		color: var(--text);
	}
	.track,
	.arc {
		stroke-width: 9px;
	}
	.arc.high {
		stroke-width: 14px;
	}
	.track {
		stroke: var(--line-2);
	}
	.arc {
		stroke: var(--accent-mark);
	}
	.rt {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
		min-width: 0;
		flex: 1 1 6rem;
	}
	h3 {
		margin: 0;
		font-size: 0.9375rem;
	}
	.hi {
		font-size: 0.8125rem;
		font-weight: 700;
	}
	.rv {
		font-family: var(--mono);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.rn {
		font-size: 0.78rem;
		color: var(--faint);
	}
	@media (forced-colors: active) {
		.track {
			stroke: GrayText;
		}
		.arc {
			stroke: CanvasText;
		}
	}
</style>
