<script lang="ts">
	// The "Guide" button in the head of a page: its guide on the website, in a new tab.
	import Icon from './Icon.svelte';
	let { href, about }: { /** From docUrl, so the test of the website's links reads it. */ href: string; about?: string } = $props();
</script>

<a class="button guide" {href} target="_blank" rel="noopener noreferrer"><Icon name="book" /> Guide<span class="sr">{about ? ` to ${about}` : ''} (opens in a new tab)</span></a>

<style>
	.guide {
		gap: 0.5rem;
	}
	.guide :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	@media (max-width: 56.24rem) {
		:global(.head .actions) .guide,
		:global(.panel-actions) .guide {
			width: var(--target);
			padding: 0;
			gap: 0;
			font-size: 0;
		}
		:global(.head .actions) .guide :global(.icon),
		:global(.panel-actions) .guide :global(.icon) {
			width: 1.25rem;
			height: 1.25rem;
		}
	}
</style>
