<script lang="ts">
	// The head of every Settings section page (plan 0027 D2): the breadcrumb, the page's one <h1> (it takes focus on arrival,
	// as every page's does), the description and the title of the browser tab. On a phone the breadcrumb is one 44 px back
	// link and the section name sits beside it; the <h1> stays in the page, visually hidden, with the full "Security:
	// Sessions" so the heading and the focus target are the same on every width.
	import type { Snippet } from 'svelte';
	import redirectHash from './redirect';
	type Props = {
		/** The section, such as "Security". */
		section: string;
		/** Where the section's own page is, when this is one of its sub-pages. */
		sectionHref?: string;
		/** The sub-page, such as "Sessions". Left out on the section's own page. */
		sub?: string;
		description?: string;
		children?: Snippet;
		/** The sub-page links (SubPages), between the heading and the page. */
		pages?: Snippet;
	};
	let { section, sectionHref, sub, description, children, pages }: Props = $props();
	const heading = $derived(sub ? `${section}: ${sub}` : section);
	const tabTitle = $derived(sub ? `${sub} · ${section} · Settings · ServerDock` : `${section} · Settings · ServerDock`);
	redirectHash();
</script>

<svelte:head>
	<title>{tabTitle}</title>
</svelte:head>
<nav class="crumbs" aria-label="Breadcrumb">
	<ol>
		<li>
			<a href="/settings">Settings</a>
		</li>
		{#if sub}
			<li><a href={sectionHref ?? '/settings'}>{section}</a></li>
			<li aria-current="page">{sub}</li>
		{:else}
			<li aria-current="page">{section}</li>
		{/if}
	</ol>
</nav>
<div class="phonebar">
	<a href="/settings" class="back"><svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="m15 6-6 6 6 6" /></svg><span class="sr">Back to </span>Settings</a>
	<span class="pname" aria-hidden="true">{heading}</span>
</div>
<h1 tabindex="-1">{heading}</h1>
{#if description}<p class="sdesc">{description}</p>{/if}
{#if pages}{@render pages()}{/if}
{#if children}{@render children()}{/if}

<style>
	.crumbs ol {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem;
		margin: 0 0 0.5rem;
		padding: 0;
		list-style: none;
		font-size: 0.75rem;
		font-weight: 600;
		color: var(--faint);
	}
	h1 {
		margin-bottom: 0.25rem;
	}
	.crumbs a {
		color: inherit;
		text-decoration: none;
	}
	.crumbs li + li::before {
		content: '/';
		margin-right: 0.25rem;
		color: var(--faint);
	}
	.crumbs a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target, 2.75rem);
		margin-block: -0.625rem;
	}
	.phonebar {
		display: none;
	}
	.sdesc {
		margin: 0.125rem 0 0.75rem;
		max-width: 72ch;
		color: var(--muted);
	}
	@media (max-width: 56.1875rem) {
		.crumbs {
			display: none;
		}
		.phonebar {
			display: flex;
			flex-direction: column;
			align-items: flex-start;
			margin-bottom: 0.25rem;
		}
		.back {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
		}
		.back svg {
			width: 1.25rem;
			height: 1.25rem;
			fill: none;
			stroke: currentColor;
			stroke-width: 2;
			stroke-linecap: round;
			stroke-linejoin: round;
		}
		.pname {
			font-size: 1.375rem;
			font-weight: 600;
			letter-spacing: -0.03em;
			line-height: 1.25;
			overflow-wrap: anywhere;
		}
		.sdesc {
			font-size: 0.8125rem;
		}
		h1 {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
	}
</style>
