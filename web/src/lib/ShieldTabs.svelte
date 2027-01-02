<script lang="ts">
	// The pages of ShieldDock: what it does, what published lists say, then the protection of apps.
	import { tick } from 'svelte';
	import { page } from '$app/state';
	const PAGES = [
		['/shield', 'Overview'],
		['/shield/vulnerabilities', 'Vulnerabilities'],
		['/shield/end-of-support', 'End of support'],
		['/shield/dependencies', 'App dependencies'],
		['/shield/apps', 'App protection'],
		['/shield/bans', 'Bans'],
		['/shield/ssh', 'SSH protection'],
		['/shield/network', 'Network data'],
		['/shield/cloudflare', 'Cloudflare lookups']
	];
	let strip: HTMLElement | undefined = $state();
	// On a narrow screen the strip scrolls: the open tab is brought into view.
	$effect(() => {
		void page.url.pathname;
		void tick().then(() => {
			const a = strip?.querySelector<HTMLElement>('[aria-current]');
			if (a && strip) strip.scrollLeft = a.offsetLeft - (strip.clientWidth - a.offsetWidth) / 2;
		});
	});
</script>

<nav aria-label="ShieldDock pages" class="tabstrip" bind:this={strip}>
	<ul role="list">
		{#each PAGES as [href, label] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}>{label}</a></li>{/each}
	</ul>
</nav>
