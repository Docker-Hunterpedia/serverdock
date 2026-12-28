<script lang="ts">
	// PREVIEW (phase 3, part 3D): the head and tabs of the "Many servers" screens.
	import { page } from '$app/state';
	import { tick, type Snippet } from 'svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import GuideLink from '../../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../../lib/preview/PreviewNote.svelte';
	import { uptime } from '../../../../lib/preview/fleet/uptime.svelte';

	let { children }: { children: Snippet } = $props();
	const base = '/preview/fleet';
	const TABS = [
		['', 'Overview', 'Many servers', 'Look after several servers from one place.'],
		['/updates', 'Updates', 'Update several servers', 'One server first, then the others. It stops at the first failure.'],
		['/uptime', 'Uptime', 'Uptime checks', 'ServerDock asks your sites if they are there, and tells you when they are not.'],
		['/status', 'Status pages', 'Status pages', 'A page that tells your visitors what works.'],
		['/staging', 'Staging', 'Copy a project to staging', 'A second copy to try changes on, with its own data.'],
		['/databases', 'Databases', 'Database health', 'What your databases are doing, in plain words.']
	];
	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const here = $derived(TABS.find((t) => path === `${base}${t[0]}`) ?? TABS[0]);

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

<svelte:head><title>{here[2]} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">Infrastructure</p>
		<PageHeading>{here[2]}</PageHeading>
		<p class="sub">{here[3]}</p>
	</div>
	<div class="actions"><GuideLink /></div>
</div>
<nav aria-label="Many servers pages" class="tabstrip" bind:this={strip}>
	<ul role="list">
		{#each TABS as [sub, title] (sub)}<li><a href="{base}{sub}" aria-current={here[0] === sub ? 'page' : undefined}>{title}</a></li>{/each}
	</ul>
</nav>
<PreviewNote failure={here[0] !== ''}>
	{#if here[0] === '/uptime'}
		<button type="button" class="link" aria-pressed={uptime.single} onclick={() => (uptime.single = !uptime.single)}>{uptime.single ? 'One server: show several' : 'Show with only one server'}</button>
	{/if}
</PreviewNote>

{@render children()}

<style>
	.tabstrip {
		position: relative;
		margin-bottom: 1.125rem;
	}
</style>
