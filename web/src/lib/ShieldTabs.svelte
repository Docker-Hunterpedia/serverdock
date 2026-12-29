<script lang="ts">
	// The pages of ShieldDock: what it does, then the four that belong to the protection of apps.
	import { page } from '$app/state';
	const PAGES = [
		['/shield', 'Overview'],
		['/shield/apps', 'App protection'],
		['/shield/bans', 'Bans'],
		['/shield/ssh', 'SSH protection'],
		['/shield/network', 'Network data'],
		['/shield/cloudflare', 'Cloudflare lookups']
	];
</script>

<nav aria-label="ShieldDock pages" class="tabstrip">
	<ul role="list">
		{#each PAGES as [href, label] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}>{label}</a></li>{/each}
	</ul>
</nav>
