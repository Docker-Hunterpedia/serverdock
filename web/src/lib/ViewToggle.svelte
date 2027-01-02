<script lang="ts">
	// The projects as cards, or every service in a list: two pages, so Back and bookmarks work.
	import Icon from './Icon.svelte';
	let { list = false }: { list?: boolean } = $props();
</script>

<nav class="vt" aria-label="View">
	<a href="/projects" aria-current={list ? undefined : 'page'} title="Cards"><Icon name="overview" /><span class="sr">Cards</span></a>
	<a href="/services" aria-current={list ? 'page' : undefined} title="List"><Icon name="list" /><span class="sr">List</span></a>
</nav>

<style>
	.vt {
		display: inline-flex;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
	}
	a {
		display: grid;
		place-items: center;
		width: var(--target);
		height: var(--target);
		border-radius: 0.4375rem;
		color: var(--muted);
	}
	a:hover {
		color: var(--text);
	}
	a[aria-current] {
		background: var(--surface-2);
		color: var(--text);
	}
	/* A phone shows the cards: the list of services is reached from the count of services. */
	@media (max-width: 56.24rem) {
		.vt {
			display: none;
		}
	}
	@media (forced-colors: active) {
		a[aria-current] {
			border: 2px solid CanvasText;
		}
	}
</style>
