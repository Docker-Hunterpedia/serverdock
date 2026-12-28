<script lang="ts">
	// One bar for each of the last 90 days. A bad day is shorter, not only another colour, and the words under it say the same.
	import type { Day } from './days';
	let { days, label, words = true }: { days: Day[]; label: string; words?: boolean } = $props();
	const bad = $derived(days.filter((d) => d === 1 || d === 2).length);
	const known = $derived(days.filter((d) => d !== 3).length);
	const summary = $derived(
		!known ? 'No data yet' : `${bad === 0 ? 'No problems' : bad === 1 ? '1 day with problems' : `${bad} days with problems`}${known < 90 ? ` in ${known} days` : ' in 90 days'}`
	);
	const H = [24, 15, 7, 2];
	const TONE = ['icon-ok', 'icon-warn', 'icon-error', ''];
</script>

<div class="bars">
	<svg viewBox="0 0 360 24" preserveAspectRatio="none" role="img" aria-label="{label}: {summary}">
		{#each days as d, i (i)}<rect class="d{d} {TONE[d]}" x={i * 4} y={24 - H[d]} width="2.8" height={H[d]} />{/each}
	</svg>
	{#if words}<span class="sum">{summary}</span>{/if}
</div>

<style>
	/* A table gives the bars room; a card on a phone gives what it has. */
	@media (min-width: 56.25rem) {
		.bars {
			min-width: 9rem;
		}
	}
	svg {
		display: block;
		width: 100%;
		height: 1.5rem;
	}
	/* The tones of the status icons (app.css). */
	rect {
		fill: currentColor;
	}
	.d3 {
		color: var(--field);
	}
	.sum {
		display: block;
		color: var(--faint);
		font-size: 0.75rem;
	}
	@media (forced-colors: active) {
		rect {
			fill: CanvasText;
		}
	}
</style>
