<script lang="ts">
	// A card: a section named by its h2, with an optional actions slot beside the heading (plan 0016 D9).
	import type { Snippet } from 'svelte';
	type Props = {
		id: string;
		title: string;
		/** A step number such as "2 · ": decoration, not read (the heading is its words). */
		prefix?: string;
		/** Words only a screen reader needs before the title (the Services page says "Project" before the project's name). */
		srTitle?: string;
		testid?: string;
		strong?: boolean;
		/** false: a named group, not a landmark (a page with many cards, such as one per project). */
		landmark?: boolean;
		/** The heading is where focus goes after moving between a service's sections (it is never a tab stop). */
		subpage?: boolean;
		actions?: Snippet;
		children: Snippet;
	};
	let { id, title, prefix, srTitle, testid, strong, landmark = true, subpage, actions, children }: Props = $props();
</script>

<svelte:element this={landmark ? 'section' : 'div'} class="panel" class:strong role={landmark ? undefined : 'group'} aria-labelledby="{id}-title" data-testid={testid}>
	<div class="panel-head">
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (tabindex -1 only: programmatic focus after a route change, never a tab stop) -->
		<h2 id="{id}-title" tabindex={subpage ? -1 : undefined} data-subpage={subpage ? '' : undefined}>{#if prefix}<span aria-hidden="true">{prefix}</span>{/if}{#if srTitle}<span class="sr">{srTitle} </span>{/if}{title}</h2>
		{#if actions}<div class="panel-actions">{@render actions()}</div>{/if}
	</div>
	<div class="panel-body">{@render children()}</div>
</svelte:element>

<style>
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
	/* A table or card list ends the card: no extra gap under it. */
	.panel-body :global(table),
	.panel-body :global(.cards) {
		margin-bottom: 0;
	}
</style>
