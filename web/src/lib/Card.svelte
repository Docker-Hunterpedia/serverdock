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
		/** How many entries the card holds, beside its heading. */
		count?: number;
		/** Only the heading shows; `actions` holds the button that opens it again. */
		folded?: boolean;
		children: Snippet;
		/** The heading's id when something else points at it; it can then take focus. */
		headingId?: string;
	};
	let { id, title, srTitle, testid, landmark = true, subpage, wide, actions, count, folded = false, children, headingId }: Props = $props();
</script>

<svelte:element this={landmark ? 'section' : 'div'} class={['panel', { wide }]} role={landmark ? undefined : 'group'} aria-labelledby={headingId ?? `${id}-title`} data-testid={testid}>
	<div class={['panel-head', { folded }]}>
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (tabindex -1 only: programmatic focus after a route change, never a tab stop) -->
		<h2 id={headingId ?? `${id}-title`} tabindex={subpage || headingId ? -1 : undefined} data-subpage={subpage ? '' : undefined}>{#if srTitle}<span class="sr">{srTitle} </span>{/if}{title}</h2>
		{#if count}<span class="count" aria-hidden="true">{count}</span>{/if}
		{#if actions}<div class="panel-actions">{@render actions()}</div>{/if}
	</div>
	{#if !folded}<div class="panel-body" id="{id}-body">{@render children()}</div>{/if}
</svelte:element>

<style>
	.panel-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		min-height: 2.75rem;
		padding: 0.375rem min(1rem, 5vw);
		border-bottom: 1px solid var(--line);
	}
	.folded {
		border-bottom: 0;
	}
	h2 {
		margin: 0;
		font-size: 0.9375rem;
		font-weight: 600;
	}
	.count {
		margin-right: auto;
		margin-left: -0.375rem;
		color: var(--faint);
		font-size: 0.9375rem;
		font-weight: 600;
	}
	.panel-actions {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.panel-body {
		padding: 0.875rem min(1rem, 5vw) 1rem;
	}
	@media (max-width: 56.24rem) {
		.panel-head {
			gap: 0.5rem;
			padding: 0.5rem 0.75rem;
		}
		/* The title gives way first (it wraps), so that it and its buttons stay one row. */
		h2 {
			flex: 1 1 4.5rem;
			min-width: 0;
			overflow-wrap: anywhere;
		}
		.panel-actions {
			flex-wrap: wrap;
			justify-content: flex-end;
			gap: 0.5rem;
			max-width: 100%;
			margin-left: auto;
		}
		.count {
			margin-right: auto;
			margin-left: -0.25rem;
		}
		h2:has(+ .count) {
			flex: 0 1 auto;
		}
		.panel-body {
			padding: 0.875rem 0.75rem;
		}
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
