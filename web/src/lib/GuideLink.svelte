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
</style>
