<script lang="ts">
	// PREVIEW (phase 3): the head of one server's page, its menus and its tabs.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, type Snippet } from 'svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import GuideLink from '../../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../../lib/preview/PreviewNote.svelte';
	import ServerMenus from '../../../../lib/preview/ServerMenus.svelte';
	import { head, serverInfo, serverTime } from '../../../../lib/preview/machine.svelte';
	import { version } from '../../../../lib/preview/update.svelte';
	import { serverPath } from '../../../../lib/servers';

	let { children }: { children: Snippet } = $props();
	const name = $derived(page.params.name ?? 'local');
	const info = $derived(serverInfo(name));
	const base = $derived(serverPath(name));
	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const TABS = [
		['', 'Overview'],
		['/services', 'Services'],
		['/logs', 'Logs'],
		['/firewall', 'Firewall'],
		['/updates', 'Updates'],
		['/disk', 'Disk'],
		['/terminal', 'Terminal'],
		['/settings', 'Settings']
	];
	let now = $state(new Date());
	const timer = setInterval(() => (now = new Date()), 15_000);
	onDestroy(() => clearInterval(timer));
	onMount(() => void (head.hidden = false));

	let strip: HTMLElement | undefined = $state();
	// On a narrow screen the strip of tabs scrolls: the open tab is brought into view.
	$effect(() => {
		void path;
		void tick().then(() => {
			const a = strip?.querySelector<HTMLElement>('[aria-current]');
			if (a && strip) strip.scrollLeft = a.offsetLeft - (strip.clientWidth - a.offsetWidth) / 2;
		});
	});
</script>

{#if !head.hidden}
	<div class="head server-head">
		<div>
			<p class="eyebrow"><a href="/infrastructure">Infrastructure</a> / <a href="/servers">Servers</a></p>
			<PageHeading>{info.label} <Badge icon="ok" word="Connected" /></PageHeading>
			<ul class="facts" role="list">
				<li><code>{info.address}</code></li>
				<li>Ubuntu 24.04</li>
				<li>ServerDock {version()}</li>
				<li>up {info.upDays} days</li>
				<li>{serverTime(now)}</li>
			</ul>
		</div>
		<div class="actions">
			<ServerMenus {name} />
			<GuideLink />
		</div>
	</div>
	<nav aria-label="{info.label} pages" class="tabstrip" bind:this={strip}>
		<ul role="list">
			{#each TABS as [sub, title] (sub)}<li><a href="{base}{sub}" aria-current={path === `${base}${sub}` ? 'page' : undefined}>{title}</a></li>{/each}
		</ul>
	</nav>
	<PreviewNote />
{/if}

{@render children()}

<style>
	.server-head {
		align-items: flex-start;
	}
	.server-head .actions {
		align-items: center;
	}
	.facts {
		display: flex;
		flex-wrap: wrap;
		margin: 0.25rem 0 0;
		padding: 0;
		list-style: none;
		color: var(--faint);
	}
	.facts li:not(:last-child)::after {
		content: '·';
		content: '·' / '';
		padding: 0 0.5rem;
	}
	/* A phone: the three buttons of the head share one row. */
	@media (max-width: 56.24rem) {
		.server-head .actions {
			flex-wrap: nowrap;
		}
		.server-head .actions :global(.trigger),
		.server-head .actions :global(.guide) {
			gap: 0.375rem;
			padding-inline: 0.5rem;
			white-space: nowrap;
		}
	}
	@media (max-width: 22.5rem) {
		.server-head .actions {
			flex-wrap: wrap;
		}
	}
	.tabstrip {
		position: relative;
		margin-bottom: 1.125rem;
	}
</style>
