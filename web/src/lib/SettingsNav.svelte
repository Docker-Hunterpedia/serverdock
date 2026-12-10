<script lang="ts">
	// The sub-navigation of Settings: Security, Registries, HTTPS and Panel address. The current page is marked
	// (aria-current, bold, a 2 px border), not just coloured.
	import { page } from '$app/state';
	const items = [
		['security', 'Security'],
		['registries', 'Registries'],
		['https', 'HTTPS'],
		['panel', 'Panel address']
	] as const;
	const current = $derived(page.url.pathname.split('/')[2]);
</script>

<nav aria-label="Settings">
	<ul class="snav" role="list">
		{#each items as [key, label] (key)}
			<li><a href="/settings/{key}" aria-current={current === key ? 'page' : undefined}>{label}</a></li>
		{/each}
	</ul>
</nav>
