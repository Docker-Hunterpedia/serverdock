<script lang="ts">
	// The sub-navigation of Settings: Security, Registries, Builds, HTTPS, Panel address, Notifications, Housekeeping, Database backups, Panel backups and updates. The current page is marked
	// (aria-current, bold, a 2 px border), not just coloured. On a phone it is one row that scrolls sideways inside
	// its own box: the current link is brought into view on every navigation, and a line of text says it scrolls
	// whenever it does.
	import { page } from '$app/state';
	const items = [
		['security', 'Security'],
		['registries', 'Registries'],
		['builds', 'Builds'],
		['https', 'HTTPS'],
		['panel', 'Panel address'],
		['notifications', 'Notifications'],
		['housekeeping', 'Housekeeping'],
		['backups', 'Database backups'],
		['maintenance', 'Panel backups and updates']
	] as const;
	const current = $derived(page.url.pathname.split('/')[2]);

	let list: HTMLUListElement | undefined = $state();
	let overflows = $state(false);

	$effect(() => {
		void current;
		list?.querySelector<HTMLElement>('[aria-current="page"]')?.scrollIntoView({ inline: 'nearest', block: 'nearest', behavior: 'instant' });
	});
	$effect(() => {
		const el = list;
		if (!el) return;
		const measure = () => (overflows = el.scrollWidth > el.clientWidth + 1);
		measure();
		const ro = new ResizeObserver(measure);
		ro.observe(el);
		void document.fonts?.ready.then(measure);
		return () => ro.disconnect();
	});
</script>

<nav aria-label="Settings">
	<ul class="snav" role="list" bind:this={list}>
		{#each items as [key, label] (key)}
			<li><a href="/settings/{key}" aria-current={current === key ? 'page' : undefined}>{label}</a></li>
		{/each}
	</ul>
	<p class="hint snav-cue" hidden={!overflows}>Scroll sideways for more sections</p>
</nav>
