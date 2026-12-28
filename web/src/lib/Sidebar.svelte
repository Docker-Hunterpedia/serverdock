<script lang="ts">
	// Every page of the panel beside the one that is open, on a wide screen. The button at its top closes it; the three
	// areas are then tabs in the top bar. The pages of Settings are listed while you are in Settings.
	import { onMount } from 'svelte';
	import Icon from './Icon.svelte';
	import InfraServers from './InfraServers.svelte';
	import { currentItem, type Area } from './nav';

	let { areas, area, path, server, onclose }: { areas: Area[]; area: string; path: string; server?: string; onclose: () => void } = $props();
	let el: HTMLElement | undefined = $state();
	let query = $state('');
	const q = $derived(query.trim().toLowerCase());
	const itemsOf = (a: Area) => (a.id !== 'settings' ? a.items : area !== 'settings' ? a.items.slice(0, 1) : a.items.filter((it) => `${it.label} ${it.words ?? ''}`.toLowerCase().includes(q)));
	// A page far down the list is brought into view when the sidebar is made, and stays where the person scrolled later.
	onMount(() => {
		const a = el?.querySelector<HTMLElement>('nav a[aria-current]');
		if (a && el && a.offsetTop > el.clientHeight - 80) el.scrollTop = a.offsetTop - el.clientHeight / 2;
	});
</script>

<div class="side" bind:this={el}>
	<nav aria-label="Main">
		<div class="top">
			<p class="eyebrow">Menu</p>
			<button type="button" id="sidebar-close" onclick={onclose} title="Close sidebar"><Icon name="collapse" /><span class="sr">Close sidebar</span></button>
		</div>
		<ul role="list" class="preview-link">
			<li><a href="/preview" aria-current={path === '/preview' ? 'page' : undefined}><Icon name="eye" />Phase 3 preview</a></li>
		</ul>
		{#each areas as a (a.id)}
			{@const now = currentItem(a.items, path)}
			<p class="eyebrow group" id="s-{a.id}">{a.title}</p>
			{#if a.id === 'settings' && area === 'settings'}
				<label class="sr" for="set-q">Search settings</label>
				<input class="search" id="set-q" type="search" placeholder="Search settings" bind:value={query} autocomplete="off" spellcheck="false" />
				<p class="none" role="status">{itemsOf(a).length ? '' : 'No setting matches.'}</p>
			{/if}
			<ul role="list" aria-labelledby="s-{a.id}">
				{#each itemsOf(a) as it (it.href)}
					<li><a href={it.href} aria-current={it !== now ? undefined : path === it.href ? 'page' : 'true'}><Icon name={it.icon} />{it.label}</a></li>
				{/each}
			</ul>
		{/each}
	</nav>
	{#if server}<InfraServers {path} {server} inside />{/if}
</div>

<style>
	.side {
		position: sticky;
		top: var(--bar-height);
		flex: none;
		width: 14.5rem;
		height: calc(100dvh - var(--bar-height));
		overflow-y: auto;
		scrollbar-width: thin;
		padding: 0.75rem 0.75rem 1.5rem;
	}
	.top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding-left: 0.625rem;
	}
	.top .eyebrow {
		margin: 0;
	}
	.top button {
		display: grid;
		place-items: center;
		padding: 0;
		border-color: transparent;
		background: none;
		color: var(--muted);
	}
	.top button:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	.group {
		margin: 1rem 0 0.25rem;
		padding: 0 0.625rem;
	}
	.search {
		width: 100%;
		margin: 0.25rem 0 0.375rem;
	}
	.none {
		margin: 0;
		padding: 0 0.625rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.preview-link {
		margin-top: 0.5rem;
	}
	ul {
		display: grid;
		gap: 0.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	nav a {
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
	nav a :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	@media (pointer: fine) {
		nav a {
			min-height: 2rem;
		}
	}
	nav a:hover {
		color: var(--text);
	}
	nav a[aria-current] {
		background: var(--surface-2);
		color: var(--text);
	}
	@media (forced-colors: active) {
		nav a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
	}
</style>
