<script lang="ts">
	import { reveal } from './reveal';
	// The pages of ShieldDock: what it does, what published lists say, then the protection of apps.
	import { tick } from 'svelte';
	import { page } from '$app/state';
	import Icon, { type NavIcon } from './Icon.svelte';
	const PAGES: [string, string, NavIcon][] = [
		['/shield', 'Overview', 'info'],
		['/shield/vulnerabilities', 'Vulnerabilities', 'shield'],
		['/shield/end-of-support', 'End of support', 'clock'],
		['/shield/dependencies', 'Dependencies', 'pkg'],
		['/shield/apps', 'App protection', 'lockshield'],
		['/shield/bans', 'Bans', 'stop'],
		['/shield/ssh', 'SSH', 'key'],
		['/shield/network', 'Network data', 'globe'],
		['/shield/cloudflare', 'Cloudflare', 'search']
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

<nav aria-label="ShieldDock pages" class="tabstrip" {@attach reveal} bind:this={strip}>
	<ul role="list">
		{#each PAGES as [href, label, icon] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}><Icon name={icon} />{label}</a></li>{/each}
	</ul>
</nav>

<style>
	/* Nine pages in one row at 1440 px. */
	.tabstrip ul {
		gap: 1rem;
	}
</style>
