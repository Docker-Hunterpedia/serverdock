<script lang="ts">
	// The "Guide" button in the head of a page: it opens the guides on the website.
	import Icon from '../Icon.svelte';
	import { SITE_URL } from '../site';
</script>

<a class="button guide" href="{SITE_URL}/guides/" target="_blank" rel="noreferrer"><Icon name="book" /> Guide<span class="sr"> (opens in a new tab)</span></a>

<style>
	.guide {
		gap: 0.5rem;
	}
	.guide :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
</style>
