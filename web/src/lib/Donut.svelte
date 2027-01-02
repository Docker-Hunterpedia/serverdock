<script lang="ts">
	// A small ring beside a usage figure (CPU, memory, disk). The number beside it says the value; the ring alone is
	// hidden from screen readers unless it is given a label of its own. Presentation attributes only: the CSP forbids
	// inline styles. "high" draws it thicker, beside the word, never a colour alone.
	let { pct, label, high = false }: { pct?: number; label?: string; high?: boolean } = $props();
	const part = $derived(pct === undefined ? undefined : Math.max(0, Math.min(pct, 100)));
</script>

<svg class={['donut', { high }]} viewBox="0 0 24 24" role={label ? 'img' : undefined} aria-label={label} aria-hidden={label ? undefined : 'true'} focusable="false">
	<circle class="track" cx="12" cy="12" r="9" />
	{#if part !== undefined}<circle class="arc" cx="12" cy="12" r="9" pathLength="100" stroke-dasharray="{part} 100" transform="rotate(-90 12 12)" />{/if}
</svg>

<style>
	.donut {
		display: inline-block;
		width: 1.375rem;
		height: 1.375rem;
		flex: none;
		vertical-align: -0.3125rem;
		fill: none;
		stroke-width: 4;
	}
	.high {
		stroke-width: 6;
	}
	.track {
		stroke: var(--line-2);
	}
	.arc {
		stroke: var(--accent-mark);
	}
	@media (forced-colors: active) {
		.track {
			stroke: Canvas;
		}
		.arc {
			stroke: CanvasText;
		}
	}
</style>
