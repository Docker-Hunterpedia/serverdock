<script lang="ts">
	// PREVIEW (phase 3, part 3C): the head and tabs of the Security pages of ShieldDock.
	import { page } from '$app/state';
	import { tick, type Snippet } from 'svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import GuideLink from '../../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../../lib/preview/PreviewNote.svelte';
	import { ssh } from '../../../../lib/preview/security/ssh.svelte';

	let { children }: { children: Snippet } = $props();
	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const TABS = [
		['', 'Overview'],
		['/vulnerabilities', 'Vulnerabilities'],
		['/end-of-support', 'End of support'],
		['/ssh', 'SSH protection'],
		['/dependencies', 'App dependencies']
	];
	const base = '/preview/security';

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

<div class="head">
	<div>
		<PageHeading>ShieldDock</PageHeading>
		<p class="sub">Known security problems on your servers and apps, and how to fix them.</p>
	</div>
	<div class="actions"><GuideLink /></div>
</div>
<nav aria-label="ShieldDock security pages" class="tabstrip" bind:this={strip}>
	<ul role="list">
		{#each TABS as [sub, title] (sub)}<li><a href="{base}{sub}" aria-current={path === `${base}${sub}` ? 'page' : undefined}>{title}</a></li>{/each}
	</ul>
</nav>
<PreviewNote>
	{#if ssh.waiting && ssh.left > 5}<button type="button" class="link" onclick={() => (ssh.left = 5)}>Shorten the countdown</button>{/if}
</PreviewNote>

{@render children()}

<style>
	.tabstrip {
		position: relative;
		margin-bottom: 1.125rem;
	}
</style>
