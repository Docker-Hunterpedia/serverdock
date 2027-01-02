<script lang="ts">
	import { reveal } from './reveal';
	// The links between a section's sub-pages (plan 0027 D2). They are links, not ARIA tabs, so Back, bookmarks and deep
	// links work. The current one has aria-current="page", a filled background and bold text (app.css, .tabstrip). A count is written as text; a
	// page with a problem has the icon and the hidden words "(problem)". On a phone the row scrolls sideways and the current link is brought into view.
	import Icon, { type NavIcon } from './Icon.svelte';
	import StatusIcon from './StatusIcon.svelte';
	type Item = { href: string; label: string; icon: NavIcon; count?: number; problem?: 'warn' | 'error' };
	let { section, items, current, pills = false }: { section: string; items: Item[]; current: string; pills?: boolean } = $props();
	let list: HTMLUListElement | undefined = $state();
	$effect(() => {
		void current;
		list?.querySelector<HTMLElement>('[aria-current="page"]')?.scrollIntoView({ inline: 'nearest', block: 'nearest', behavior: 'instant' });
	});
</script>

<nav aria-label="{section} pages" class="tabstrip subpages {pills ? 'pills' : ''}" {@attach reveal}>
	<ul role="list" bind:this={list}>
		{#each items as it (it.href)}
			<li>
				<a href={it.href} aria-current={current === it.href ? 'page' : undefined}
					><Icon name={it.icon} />{it.label}{#if it.count !== undefined}{' '}<span class="n">{it.count}</span>{/if}{#if it.problem}{' '}<StatusIcon name={it.problem} /><span class="sr"> (problem)</span>{/if}</a
				>
			</li>
		{/each}
	</ul>
</nav>

<style>
	.subpages {
		margin-top: 0.75rem;
	}
	.n {
		color: var(--faint);
		font-weight: 400;
	}
</style>
