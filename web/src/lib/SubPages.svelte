<script lang="ts">
	// The links between a section's sub-pages (plan 0027 D2). They are links, not ARIA tabs, so Back, bookmarks and deep
	// links work. The current one has aria-current="page", a 3 px underline and bold text. A count is written as text; a
	// page with a problem has the icon and the hidden words "(problem)". On a phone the row scrolls sideways with a fade on
	// the right edge, and the current link is brought into view.
	import StatusIcon from './StatusIcon.svelte';
	type Item = { href: string; label: string; count?: number; problem?: 'warn' | 'error' };
	let { section, items, current }: { section: string; items: Item[]; current: string } = $props();
	let list: HTMLUListElement | undefined = $state();
	$effect(() => {
		void current;
		list?.querySelector<HTMLElement>('[aria-current="page"]')?.scrollIntoView({ inline: 'nearest', block: 'nearest', behavior: 'instant' });
	});
</script>

<nav aria-label="{section} pages" class="subpages">
	<ul role="list" bind:this={list}>
		{#each items as it (it.href)}
			<li>
				<a href={it.href} aria-current={current === it.href ? 'page' : undefined}
					>{it.label}{#if it.count !== undefined}{' '}<span class="n">{it.count}</span>{/if}{#if it.problem}{' '}<StatusIcon name={it.problem} /><span class="sr"> (problem)</span>{/if}</a
				>
			</li>
		{/each}
	</ul>
</nav>

<style>
	.subpages {
		position: relative;
		margin: 0.5rem 0 1rem;
		border-bottom: 1px solid var(--line2);
	}
	ul {
		display: flex;
		gap: 0.25rem;
		margin: 0;
		padding: 0 0 0 0;
		list-style: none;
		overflow-x: auto;
		scroll-padding-inline: 0.5rem;
	}
	a {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		min-height: 2.75rem;
		padding: 0 0.75rem;
		color: var(--muted);
		text-decoration: none;
		white-space: nowrap;
		border-bottom: 3px solid transparent;
	}
	a:hover {
		color: var(--text);
	}
	a[aria-current='page'] {
		color: var(--text);
		font-weight: 700;
		border-bottom-color: var(--text);
	}
	.n {
		color: var(--faint);
		font-weight: 400;
	}
	@media (max-width: 56.1875rem) {
		.subpages::after {
			content: '';
			position: absolute;
			top: 0;
			right: 0;
			bottom: 0;
			width: 1.5rem;
			pointer-events: none;
			background: linear-gradient(to right, transparent, var(--bg));
		}
	}
	@media (forced-colors: active) {
		a[aria-current='page'] {
			border-bottom-color: Highlight;
		}
		.subpages::after {
			display: none;
		}
	}
</style>
