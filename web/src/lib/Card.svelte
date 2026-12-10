<script lang="ts">
	// A card: a section named by its h2, with an optional actions slot beside the heading (plan 0016 D9).
	import type { Snippet } from 'svelte';
	type Props = { id: string; title: string; testid?: string; strong?: boolean; actions?: Snippet; children: Snippet };
	let { id, title, testid, strong, actions, children }: Props = $props();
</script>

<section class="panel" class:strong aria-labelledby="{id}-title" data-testid={testid}>
	<div class="panel-head">
		<h2 id="{id}-title">{title}</h2>
		{#if actions}<div class="panel-actions">{@render actions()}</div>{/if}
	</div>
	<div class="panel-body">{@render children()}</div>
</section>

<style>
	.panel {
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.875rem;
		min-width: 0;
	}
	.strong {
		border: 2px solid var(--text);
	}
	.panel-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 1rem 1.125rem 0.375rem;
	}
	h2 {
		margin: 0;
		font-size: 1rem;
	}
	.panel-actions {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.panel-body {
		padding: 0.375rem 1.125rem 1.125rem;
	}
</style>
