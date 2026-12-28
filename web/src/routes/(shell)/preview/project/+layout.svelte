<script lang="ts">
	// PREVIEW (phase 3): the new project page. The path of the project with its two switchers, the tabs, and the menu and
	// dialogs every one of these pages shares.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { createEntries } from '../../../../lib/preview/project/actions';
	import Dialogs from '../../../../lib/preview/project/Dialogs.svelte';
	import Menu from '../../../../lib/preview/project/Menu.svelte';
	import { openMenu } from '../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../lib/preview/project/PIcon.svelte';
	import { say, shop } from '../../../../lib/preview/project/state.svelte';

	let { children } = $props();
	const base = '/preview/project';
	const path = $derived(page.url.pathname.replace(/\/$/, ''));
	const service = $derived(path === `${base}/service` ? (page.url.searchParams.get('name') ?? 'api') : '');
	const docker = $derived(path === `${base}/docker-networks`);
	const TABS = [
		['', 'Canvas'],
		['grid', 'Grid'],
		['variables', 'Variables'],
		['networks', 'Networks'],
		['previews', 'Previews'],
		['settings', 'Settings']
	];

	function projects(button: HTMLElement) {
		openMenu(
			'Projects',
			[
				{ label: 'shop', checked: true, onpick: () => void goto(base) },
				{ label: 'blog', checked: false, onpick: () => say('This preview only has the project shop.') },
				'separator',
				{ label: 'All projects', onpick: () => void goto('/') }
			],
			button
		);
	}
	function environments(button: HTMLElement) {
		openMenu(
			'Environments',
			[
				...Object.keys(shop.environments).map((e) => ({
					label: e,
					checked: e === shop.env,
					hint: e === shop.defaultEnv ? 'Default' : undefined,
					onpick: () => {
						shop.env = e;
						if (service) void goto(base);
					}
				})),
				'separator' as const,
				{ label: 'New environment', icon: 'plus' as const, onpick: () => void goto(`${base}/settings#environments`) }
			],
			button
		);
	}
</script>

<div class="phead" class:canvas={path === base}>
	<div class="pathrow">
		<nav aria-label="Where you are">
			<ol role="list">
				{#if docker}
					<li><a href="/docker/networks">Docker</a></li>
					<li><span aria-current="page">Networks</span></li>
				{:else}
					<li><a href="/">Projects</a></li>
					<li><button type="button" aria-haspopup="menu" onclick={(e) => projects(e.currentTarget)}><span class="sr">Project </span><b>{shop.name}</b> <PIcon name="chevron" /></button></li>
					<li><button type="button" aria-haspopup="menu" onclick={(e) => environments(e.currentTarget)}><span class="sr">Environment </span>{shop.env} <PIcon name="chevron" /></button></li>
					{#if service}<li><span aria-current="page">{service}</span></li>{/if}
				{/if}
			</ol>
		</nav>
		<p class="pv">Preview: example data, nothing runs</p>
	</div>
	{#if !service && !docker}
		<div class="tabrow">
			<nav aria-label="Project pages" class="tabs">
				{#each TABS as [seg, label] (seg)}
					{@const on = path === (seg ? `${base}/${seg}` : base)}
					<a href={seg ? `${base}/${seg}` : `${base}?view=canvas`} aria-current={on ? 'page' : undefined}>{label}</a>
				{/each}
			</nav>
			{#if path === base}
				<button type="button" class="primary create" aria-haspopup="menu" onclick={(e) => openMenu('Create', createEntries(), e.currentTarget)}><PIcon name="plus" /> Create</button>
			{/if}
		</div>
	{/if}
</div>

{@render children()}

<p class="toast" role="status" class:on={!!shop.message}>{shop.message}</p>
<Menu />
<Dialogs />

<style>
	/* The canvas runs to the edges of the window's content area; the other pages keep the usual room. */
	:global(.page:has(#main [data-canvas])) {
		max-width: none;
	}
	:global(#main:has([data-canvas])) {
		padding: 0;
	}
	:global(#main:has(.phead)) {
		padding-top: 0.5rem;
	}
	:global(#main:has([data-canvas])) {
		padding-top: 0;
	}
	.phead {
		margin-bottom: 1.5rem;
	}
	.phead.canvas {
		margin: 0;
		padding: 0.5rem 1.5rem 0;
	}
	.pathrow {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0 1rem;
		min-height: var(--target);
	}
	ol {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: flex;
		align-items: center;
	}
	li + li::before {
		content: '/';
		content: '/' / '';
		padding: 0 0.5rem;
		color: var(--faint);
	}
	li a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		color: var(--muted);
		text-decoration: none;
	}
	li a:hover {
		color: var(--text);
	}
	li button {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		padding: 0 0.375rem;
		border: 0;
		background: none;
		color: var(--text);
	}
	li [aria-current] {
		font-weight: 600;
	}
	li :global(.picon) {
		color: var(--faint);
	}
	.pv {
		margin: 0;
		padding: 0.125rem 0.625rem;
		border: 1px dashed var(--line-2);
		border-radius: 0.625rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.tabrow {
		display: flex;
		align-items: center;
		gap: 1rem;
		border-bottom: 1px solid var(--line);
	}
	.canvas .tabrow {
		margin: 0 -1.5rem;
		padding: 0 1.5rem;
		min-height: 3rem;
	}
	.tabs {
		display: flex;
		flex: 1;
		min-width: 0;
		gap: 1.5rem;
		overflow-x: auto;
		scrollbar-width: none;
		align-self: stretch;
	}
	.tabs a {
		display: inline-flex;
		align-items: center;
		flex: none;
		min-height: var(--target);
		padding: 0 0.125rem;
		border-bottom: 2px solid transparent;
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
	}
	.tabs a:hover,
	.tabs a[aria-current] {
		color: var(--text);
	}
	.tabs a[aria-current] {
		border-bottom-color: var(--text);
	}
	.tabs a:focus-visible {
		outline-offset: -3px;
	}
	.create {
		gap: 0.375rem;
		flex: none;
	}
	.toast {
		position: fixed;
		left: 50%;
		bottom: 4.75rem;
		z-index: 20;
		width: max-content;
		max-width: calc(100vw - 2rem);
		margin: 0;
		transform: translateX(-50%);
		pointer-events: none;
	}
	.toast.on {
		padding: 0.5rem 0.875rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	@media (max-width: 56.24rem) {
		:global(#main:has(.phead)) {
			padding-top: 0.5rem;
		}
		:global(#main:has([data-canvas])) {
			padding-top: 0;
		}
		.phead.canvas {
			padding-inline: 1rem;
		}
		.canvas .tabrow {
			margin-inline: -1rem;
			padding-inline: 1rem;
		}
		.tabs {
			gap: 1.125rem;
		}
	}
</style>
