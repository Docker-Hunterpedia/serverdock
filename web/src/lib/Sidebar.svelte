<script lang="ts">
	// Every page of the panel beside the one that is open, on a wide screen: the middle of the menu panel. When the menu
	// is closed the three areas are tabs instead.
	import { onMount } from 'svelte';
	import Icon from './Icon.svelte';
	import SettingsMenu from './SettingsMenu.svelte';
	import { currentItem, type Area } from './nav';

	let { areas, path }: { areas: Area[]; path: string } = $props();
	let el: HTMLElement | undefined = $state();
	// A page far down the list is brought into view when the sidebar is made, and stays where the person scrolled later.
	onMount(() => {
		const a = el?.querySelector<HTMLElement>('nav a[aria-current]');
		if (a && el && a.offsetTop > el.clientHeight - 80) el.scrollTop = a.offsetTop - el.clientHeight / 2;
	});
</script>

<div class="side" bind:this={el}>
	<nav aria-label="Main">
		{#each areas as a (a.id)}
			{const now = $derived(currentItem(a.items, path))}
			{#if a.id === 'settings'}
				<p class="eyebrow group" id="s-{a.id}"><a href="/settings" aria-current={path === '/settings' ? 'page' : undefined}>{a.title}</a></p>
				<SettingsMenu {path} id="s-{a.id}" home={false} />
			{:else}
				<!-- The first group needs no heading: it is what the menu is for. -->
				{#if a.id !== 'projects'}<p class="eyebrow group" id="s-{a.id}">{a.title}</p>{/if}
				<ul role="list" aria-labelledby={a.id === 'projects' ? undefined : `s-${a.id}`} aria-label={a.id === 'projects' ? a.title : undefined}>
					{#each a.items as it (it.href)}
						<li><a href={it.href} aria-current={it !== now ? undefined : path === it.href ? 'page' : 'true'}><Icon name={it.icon} />{it.label}</a></li>
					{/each}
				</ul>
			{/if}
		{/each}
	</nav>
</div>

<style>
	/* The one part of the menu panel that scrolls; the padding keeps the focus ring whole. */
	.side {
		flex: 1 1 8rem;
		min-height: 0;
		overflow-y: auto;
		scrollbar-width: thin;
		margin: 0 -0.3125rem;
		padding: 0.25rem 0.3125rem;
	}
	.group {
		margin: 1.25rem 0 0.25rem;
		padding: 0 0.625rem;
	}
	.group a {
		display: flex;
		align-items: center;
		min-height: 1.5rem;
		border-radius: 0.375rem;
		text-decoration: none;
	}
	.group a:hover,
	.group a[aria-current] {
		color: var(--text);
		text-decoration: underline;
	}
	ul {
		display: grid;
		gap: 0.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	nav > ul a {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		padding: 0 0.625rem;
		border-radius: 0.4375rem;
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
	}
	nav > ul a :global(.icon) {
		width: 1rem;
		height: 1rem;
		color: var(--text);
	}
	@media (pointer: fine) {
		nav > ul a {
			min-height: 2.25rem;
		}
	}
	nav > ul a:hover {
		color: var(--text);
	}
	nav > ul a[aria-current] {
		background: var(--surface-2);
		color: var(--text);
	}
	@media (forced-colors: active) {
		nav > ul a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
	}
</style>
