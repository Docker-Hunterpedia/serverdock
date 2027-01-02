<script lang="ts">
	// One measured figure of the server (plan 0017 D6): a small ring beside the number. The picture is named by its label, which says the whole reading once; the rest is ordinary text. A threshold is
	// a word and a thicker ring, never a colour (the icon and "High" are hidden from screen readers because the label already
	// ends in ", high").
	import Donut from './Donut.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import type { Ring } from './overview';
	let { ring }: { ring: Ring } = $props();
	const centre = $derived(ring.unknown ? '◌' : ring.pct === undefined ? '—' : `${ring.pct}%`);
</script>

<div class="ring" data-ring={ring.key}>
	<div class="top">
		<h3>{ring.name}</h3>
		{#if ring.high}<span class="hi" aria-hidden="true"><StatusIcon name="high" /> High</span>{/if}
	</div>
	<div class="now">
		<Donut pct={ring.pct} label={ring.label} high={ring.high} />
		<span class="pct" aria-hidden="true">{centre}</span>
	</div>
	<p>
		{#if ring.value}<span class="rv">{ring.value}</span>{/if}
		{#if ring.note}<span>{ring.note}</span>{/if}
		{#if ring.note2}<span>{ring.note2}</span>{/if}
	</p>
</div>

<style>
	.ring {
		padding: 0.625rem 1rem;
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.625rem;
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
		font-size: 0.75rem;
		font-weight: 600;
		color: var(--faint);
	}
	.now {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0.25rem 0;
	}
	.pct {
		font-size: 1.25rem;
		font-weight: 600;
		letter-spacing: -0.03em;
	}
	.hi {
		font-size: 0.8125rem;
		font-weight: 700;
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
</style>
