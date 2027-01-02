<script lang="ts">
	// Settings in the menu: its home, then one row for each group of it. A group opens its pages below itself, one group at
	// a time; on a Settings page the group of that page is open. Nothing is stored.
	import Icon from './Icon.svelte';
	import { currentItem, settingsGroups } from './nav';

	let { path, id, onpick, home = true }: { path: string; id: string; onpick?: () => void; /** false: the menu's heading is the way to Settings' home. */ home?: boolean } = $props();
	const groups = settingsGroups();
	const now = $derived(currentItem(groups.flatMap((g) => g.items), path));
	// Set by the page that is open; a press changes it until another page is opened.
	let open = $derived(groups.find((g) => g.items.some((it) => it.href === now?.href))?.id);
</script>

<ul class="settings" role="list" aria-labelledby={id}>
	{#if home}<li><a class="item" href="/settings" aria-current={path === '/settings' ? 'page' : undefined} onclick={onpick}><Icon name="settings" /><span>All settings</span></a></li>{/if}
	{#each groups as g (g.id)}
		<li>
			<button type="button" class="item" aria-expanded={open === g.id} aria-controls="{id}-{g.id}" onclick={() => (open = open === g.id ? undefined : g.id)}><Icon name={g.icon} /><span>{g.title}</span><span class="turn" aria-hidden="true"><Icon name="chevron" /></span></button>
			<ul class="pages" role="list" id="{id}-{g.id}" hidden={open !== g.id}>
				{#each g.items as it (it.href)}<li><a href={it.href} aria-current={now?.href !== it.href ? undefined : path === it.href ? 'page' : 'true'} onclick={onpick}>{it.label}</a></li>{/each}
			</ul>
		</li>
	{/each}
</ul>

<style>
	ul {
		display: grid;
		gap: 0.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.item,
	.pages a {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		width: 100%;
		min-height: var(--target);
		padding: 0 0.625rem;
		border: 0;
		border-radius: 0.4375rem;
		background: none;
		color: var(--muted);
		font-weight: 500;
		text-align: left;
		text-decoration: none;
	}
	.item span {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.item :global(.icon) {
		width: 1rem;
		height: 1rem;
		color: var(--text);
	}
	.turn {
		display: grid;
		margin-left: auto;
		transform: rotate(-90deg);
		transition: transform 0.15s;
	}
	[aria-expanded='true'] .turn {
		transform: none;
	}
	@media (prefers-reduced-motion: reduce) {
		.turn {
			transition: none;
		}
	}
	.pages {
		margin: 0.125rem 0 0.25rem 1.125rem;
		padding-left: 0.5rem;
		border-left: 1px solid var(--line-2);
	}
	.pages[hidden] {
		display: none;
	}
	@media (pointer: fine) {
		.item {
			min-height: 2.25rem;
		}
		.pages a {
			min-height: 1.875rem;
		}
	}
	.item:hover,
	.pages a:hover,
	a[aria-current] {
		color: var(--text);
	}
	.item:hover,
	a[aria-current] {
		background: var(--surface-2);
	}
	@media (forced-colors: active) {
		a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
	}
</style>
