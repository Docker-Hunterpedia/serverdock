<script lang="ts">
	// A card: a section named by its h2, with an optional actions slot beside the heading (plan 0016 D9).
	import type { Snippet } from 'svelte';
	type Props = {
		id: string;
		title: string;
		/** Words only a screen reader needs before the title (the Services page says "Project" before the project's name). */
		srTitle?: string;
		testid?: string;
		/** false: a named group, not a landmark (a page with many cards, such as one per project). */
		landmark?: boolean;
		/** The heading is where focus goes after moving between a service's sections (it is never a tab stop). */
		subpage?: boolean;
		/** In a page of two columns (.duo): over both. */
		wide?: boolean;
		actions?: Snippet;
		children: Snippet;
	};
	let { id, title, srTitle, testid, landmark = true, subpage, wide, actions, children }: Props = $props();
</script>

<svelte:element this={landmark ? 'section' : 'div'} class={['panel', { wide }]} role={landmark ? undefined : 'group'} aria-labelledby="{id}-title" data-testid={testid}>
	<div class="panel-head">
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (tabindex -1 only: programmatic focus after a route change, never a tab stop) -->
		<h2 id="{id}-title" tabindex={subpage ? -1 : undefined} data-subpage={subpage ? '' : undefined}>{#if srTitle}<span class="sr">{srTitle} </span>{/if}{title}</h2>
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
		min-height: 3.25rem;
		padding: 0.5rem min(1.25rem, 6.25vw);
		border-bottom: 1px solid var(--line);
	}
	h2 {
		margin: 0;
		font-size: 0.9375rem;
		font-weight: 600;
	}
	.panel-actions {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.panel-body {
		padding: 1rem min(1.25rem, 6.25vw) 1.125rem;
	}
	/* The first and the last thing in a card add no space of their own to its padding. */
	.panel-body > :global(:first-child) {
		margin-top: 0;
	}
	.panel-body > :global(:last-child) {
		margin-bottom: 0;
	}
	/* A table or card list ends the card: no extra gap under it. */
	.panel-body :global(table),
	.panel-body :global(.cards) {
		margin-bottom: 0;
	}
</style>
