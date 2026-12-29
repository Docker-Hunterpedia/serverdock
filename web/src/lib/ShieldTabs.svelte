<script lang="ts">
	// The pages of ShieldDock: what it does, what published lists say, then the protection of apps.
	import { page } from '$app/state';
	const PAGES = [
		['/shield', 'Overview'],
		['/shield/vulnerabilities', 'Vulnerabilities'],
		['/shield/end-of-support', 'End of support'],
		['/shield/dependencies', 'App dependencies'],
		['/shield/apps', 'App protection'],
		['/shield/bans', 'Bans'],
		['/shield/network', 'Network data'],
		['/shield/cloudflare', 'Cloudflare lookups']
	];
</script>

<nav aria-label="ShieldDock pages" class="tabstrip">
	<ul role="list">
		{#each PAGES as [href, label] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}>{label}</a></li>{/each}
	</ul>
</nav>
