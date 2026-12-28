<script lang="ts">
	// Settings: on a wide screen the list of every section stays beside the page, with a field that narrows it. A phone has
	// the Settings home and its own way back (SettingsSection).
	import { page } from '$app/state';
	import type { Snippet } from 'svelte';
	import { closed } from '../../../lib/me.svelte';
	import { currentItem, type NavItem } from '../../../lib/nav';
	import { screen, sidebar } from '../../../lib/screen.svelte';
	import { GROUPS } from '../../../lib/settings';
	import Icon from '../../../lib/Icon.svelte';
	let { children }: { children: Snippet } = $props();

	let query = $state('');
	// The sidebar lists the same pages: this list is for when it is closed.
	const beside = $derived(screen.wide && !sidebar.open);
	const path = $derived(page.url.pathname);
	type Group = { id: string; title: string; items: NavItem[] };
	const groups: Group[] = GROUPS.map((g) => ({
		id: g.id,
		title: g.title,
		items: g.cards.filter((c) => c.href.startsWith('/settings/') && !closed(c.href)).map((c) => ({ href: c.href, label: c.title, icon: c.icon, words: c.blurb, also: c.key === 'backups' ? ['/settings/maintenance'] : undefined }))
	}));
	const q = $derived(query.trim().toLowerCase());
	const shown = $derived(groups.map((g) => ({ ...g, items: g.items.filter((it) => `${it.label} ${it.words}`.toLowerCase().includes(q)) })).filter((g) => g.items.length > 0));
	const now = $derived(currentItem(groups.flatMap((g) => g.items), path));
</script>

<!-- The page is the same element on every width: a form keeps what was typed when the window is made narrower. -->
<div class={{ two: beside }}>
	{#if beside}
		<div class="side">
			<label class="sr" for="set-q">Search settings</label>
			<input class="search" id="set-q" type="search" placeholder="Search settings" bind:value={query} autocomplete="off" spellcheck="false" />
			<nav aria-label="Settings">
				{#if !q}<ul role="list"><li><a href="/settings" aria-current={path === '/settings' ? 'page' : undefined}><Icon name="settings" /> All settings</a></li></ul>{/if}
				{#each shown as g (g.id)}
					<p class="eyebrow" id="set-{g.id}">{g.title}</p>
					<ul role="list" aria-labelledby="set-{g.id}">
						{#each g.items as it (it.href)}<li><a href={it.href} aria-current={now?.href !== it.href ? undefined : path === it.href ? 'page' : 'true'}><Icon name={it.icon} /> {it.label}</a></li>{/each}
					</ul>
				{/each}
			</nav>
			<p class="none" role="status">{shown.length === 0 ? 'No setting matches.' : ''}</p>
		</div>
	{/if}
	<div class="setmain">{@render children()}</div>
</div>

<style>
	.two {
		display: grid;
		grid-template-columns: 14.5rem minmax(0, 1fr);
		gap: 2.5rem;
	}
	.side {
		position: sticky;
		top: calc(var(--bar-height) + 1.5rem);
		align-self: start;
		max-height: calc(100dvh - var(--bar-height) - 3rem);
		overflow-y: auto;
		scrollbar-width: thin;
		padding: 4px; /* room for the focus ring inside the scroller */
	}
	.side .search {
		width: 100%;
		margin-bottom: 0.75rem;
	}
	.side .eyebrow {
		margin: 1rem 0 0.25rem;
		padding: 0 0.625rem;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.side a {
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
	@media (pointer: fine) {
		.side a {
			min-height: 2rem;
		}
	}
	.side a :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.side a:hover {
		color: var(--text);
	}
	.side a[aria-current] {
		background: var(--surface-2);
		color: var(--text);
	}
	.none {
		color: var(--muted);
	}
	@media (forced-colors: active) {
		.side a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
	}
</style>
