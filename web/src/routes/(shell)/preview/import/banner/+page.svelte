<script lang="ts">
	// How a running move shows on the project list (a sketch of the list, with the banner above it).
	import { APPS, PROJECTS, SERVICES, plural } from '../../../../../lib/preview/import/data';
	import Banner from '../../../../../lib/preview/import/Banner.svelte';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import { chosenApps, move, product, switchedCount } from '../../../../../lib/preview/import/move.svelte';

	// Before anything is switched, the example shows a move that is part of the way.
	const done = $derived(switchedCount() || 4);
	const onDock = (p: string) => {
		const apps = APPS.filter((a) => a.services[0].startsWith(`${p}/`) && move.chosen[a.id]);
		return apps.length > 0 && apps.every((a) => (switchedCount() ? move.switched[a.group] : a.group === 'shop' || a.group === 'blog'));
	};
</script>

<svelte:head><title>Projects · ServerDock</title></svelte:head>

<Head title="Projects" sub="The project list while a move is running." />
<Banner {done} total={chosenApps().length} />

<ul role="list">
	{#each PROJECTS as p (p)}
		<li>
			<b>{p}</b>
			<span>{plural(SERVICES.filter((s) => s.project === p).length, 'service')}</span>
			<span>{p === 'monitor' ? 'Stays outside ServerDock' : onDock(p) ? 'Runs on ServerDock' : `Still in ${product()}`}</span>
		</li>
	{/each}
</ul>

<style>
	ul {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 16rem), 1fr));
		gap: 1.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		gap: 0.25rem;
		padding: 1rem 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	span {
		color: var(--muted);
		font-size: 0.8125rem;
	}
</style>
