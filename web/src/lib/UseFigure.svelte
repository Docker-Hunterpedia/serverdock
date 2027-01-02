<script lang="ts">
	// One usage figure in a list: a ring and the number. What the ring is a share of is said to screen readers and as the title.
	import Donut from './Donut.svelte';
	import { formatBytes } from './services';
	import type { Use } from './usage';
	let { use, what }: { use: Use | undefined; what: 'cpu' | 'mem' } = $props();
	const v = $derived(what === 'cpu' ? use?.cpu : use?.mem);
	const pct = $derived(v === undefined ? undefined : what === 'cpu' ? v : use?.of ? (v / use.of) * 100 : undefined);
	const of = $derived(what === 'cpu' ? 'of one core' : use?.of ? `of ${formatBytes(use.of)}${use.limit ? ' limit' : ' on the server'}` : '');
</script>

{#if v === undefined}<span aria-hidden="true">—</span><span class="sr">Not measured</span>{:else}<span class="use" title={of || undefined}>{#if pct !== undefined}<Donut {pct} />{/if}{what === 'cpu' ? `${v.toFixed(1)} %` : formatBytes(v)}{#if of}<span class="sr">{' '}{of}</span>{/if}</span>{/if}

<style>
	.use {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		vertical-align: middle;
		white-space: nowrap;
		font-variant-numeric: tabular-nums;
	}
</style>
