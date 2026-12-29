<script lang="ts">
	// The pages of ShieldDock: what it does, then the four that belong to the protection of apps.
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	let nav: HTMLElement | undefined = $state();
	// On a narrow screen the strip scrolls: the current page is brought into it.
	onMount(() => nav?.querySelector('[aria-current]')?.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' }));
	const PAGES = [
		['/shield', 'Overview'],
		['/shield/apps', 'App protection'],
		['/shield/bans', 'Bans'],
		['/shield/ssh', 'SSH protection'],
		['/shield/network', 'Network data'],
		['/shield/cloudflare', 'Cloudflare lookups']
	];
</script>

<nav aria-label="ShieldDock pages" class="tabstrip" bind:this={nav}>
	<ul role="list">
		{#each PAGES as [href, label] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}>{label}</a></li>{/each}
	</ul>
</nav>
