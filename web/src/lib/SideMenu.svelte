<script lang="ts">
	// The pages of a section as a list beside the page; where there is no room beside it, one row of pills that scrolls sideways.
	import Icon, { type NavIcon } from './Icon.svelte';
	type Item = { href: string; label: string; icon: NavIcon };
	let { label, items, current }: { label: string; items: Item[]; current: string } = $props();
	let list: HTMLUListElement | undefined = $state();
	$effect(() => {
		void current;
		const a = list?.querySelector<HTMLElement>('[aria-current]');
		if (a && list) list.scrollLeft = a.offsetLeft - 48;
	});
</script>

<nav aria-label={label}>
	<ul role="list" bind:this={list}>
		{#each items as it (it.href)}
			<li><a href={it.href} data-sveltekit-noscroll aria-current={it.href === current ? 'page' : undefined}><Icon name={it.icon} />{it.label}</a></li>
		{/each}
	</ul>
</nav>

<style>
	ul {
		position: relative;
		display: flex;
		gap: 0.25rem;
		margin: 0;
		padding: 4px; /* room for the focus ring inside the scroller */
		overflow-x: auto;
		scrollbar-width: none;
		list-style: none;
	}
	a {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		padding: 0 0.75rem;
		border: 1px solid transparent;
		border-radius: 0.5rem;
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	a :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	a:hover {
		color: var(--text);
	}
	a[aria-current] {
		background: var(--surface-2);
		border-color: var(--line-2);
		color: var(--text);
	}
	nav {
		margin: 0 0 1rem;
	}
	/* Beside the page where the page has room for both: the container's rem follows the reader's text size, the screen's does not. */
	@media (min-width: 56.25rem) {
		@container (min-width: 35rem) {
			nav {
				position: sticky;
				top: calc(var(--bar-height) + 1.5rem);
				align-self: start;
				margin: 0;
			}
			ul {
				display: grid;
			}
			a {
				white-space: normal;
			}
		}
	}
	@media (forced-colors: active) {
		a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
	}
</style>
