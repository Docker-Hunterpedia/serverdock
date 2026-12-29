<script lang="ts">
	// One bar for each of the last 90 days (plan 0063). The letters come from the server: - no data, u up, d an outage,
	// p down in planned work, ? unknown. A bad day is shorter, not only another colour, and the words under it say the same.
	let { bars, label }: { bars: string; label: string } = $props();
	const days = $derived([...bars]);
	const bad = $derived(days.filter((d) => d === 'd').length);
	const planned = $derived(days.filter((d) => d === 'p').length);
	const known = $derived(days.filter((d) => d === 'u' || d === 'd' || d === 'p').length);
	const summary = $derived.by(() => {
		if (!known) return 'No data yet';
		const days_ = (n: number) => (n === 1 ? '1 day' : `${n} days`);
		const what = bad ? `${days_(bad)} with an outage` : planned ? 'No unplanned outage' : 'No outage';
		return `${what}${planned ? `, ${days_(planned)} with planned work` : ''}, data for ${days_(known)} of 90`;
	});
	const H: Record<string, number> = { u: 24, d: 7, p: 15, '?': 2, '-': 2 };
	const TONE: Record<string, string> = { u: 'icon-ok', d: 'icon-error', p: 'icon-warn', '?': 'none', '-': 'none' };
</script>

<div class="bars">
	<svg viewBox="0 0 360 24" preserveAspectRatio="none" role="img" aria-label="{label}: {summary}">
		{#each days as d, i (i)}<rect class={TONE[d]} x={i * 4} y={24 - H[d]} width="2.8" height={H[d]} />{/each}
	</svg>
	<span class="sum">{summary}</span>
</div>

<style>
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
	rect {
		fill: currentColor;
	}
	.none {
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
