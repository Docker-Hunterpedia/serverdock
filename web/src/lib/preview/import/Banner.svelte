<script lang="ts">
	// How a running move shows on the project list.
	import PIcon from '../project/PIcon.svelte';
	import { product } from './move.svelte';
	let { done, total }: { done: number; total: number } = $props();
</script>

<aside class="move" aria-label="Move from {product()}">
	<PIcon name="import" />
	<div>
		<b>A move from {product()} is running: {done} of {total} apps switched.</b>
		<progress max={total} value={done} aria-label="Apps switched"></progress>
	</div>
	<a class="button" href={done === total ? '/preview/import/finish' : '/preview/import/switch'}>Continue</a>
</aside>

<style>
	.move {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.75rem 1rem;
		margin: 0 0 1.125rem;
		padding: 0.875rem 1rem;
		border: 1px solid var(--field);
		border-radius: 0.75rem;
		background: var(--surface-soft);
	}
	div {
		flex: 1 1 14rem;
	}
	b {
		display: block;
		font-weight: 600;
	}
	progress {
		display: block;
		width: min(20rem, 100%);
		height: 0.375rem;
		margin-top: 0.5rem;
		appearance: none;
		border: 0;
		border-radius: 999px;
		overflow: hidden;
		background: var(--surface-2);
	}
	progress::-webkit-progress-bar {
		background: var(--surface-2);
	}
	progress::-webkit-progress-value {
		background: var(--accent-mark);
	}
	progress::-moz-progress-bar {
		background: var(--accent-mark);
	}
</style>
