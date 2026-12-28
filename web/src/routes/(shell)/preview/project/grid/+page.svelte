<script lang="ts">
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import { createEntries, serviceMenu } from '../../../../../lib/preview/project/actions';
	import CardFace from '../../../../../lib/preview/project/CardFace.svelte';
	import { openMenu } from '../../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { services, shop, STATE_WORD } from '../../../../../lib/preview/project/state.svelte';

	let q = $state('');
	let type = $state('all');
	let sort = $state('recent');
	const order = ['failed', 'deploying', 'restarting', 'stopped', 'running'];
	const list = $derived(
		services()
			.filter((s) => `${s.name} ${s.type} ${s.domains.map((d) => d.name).join(' ')} ${STATE_WORD[s.state]}`.toLowerCase().includes(q.trim().toLowerCase()))
			.filter((s) => type === 'all' || (type === 'data') === (s.kind === 'database' || s.kind === 'cache'))
			.toSorted((a, b) => (sort === 'name' ? a.name.localeCompare(b.name) : sort === 'state' ? order.indexOf(a.state) - order.indexOf(b.state) : a.ago - b.ago))
	);
</script>

<svelte:head><title>Grid · {shop.name} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Services</PageHeading>
		<p class="sub">{services().length} services in {shop.env}.</p>
	</div>
	<div class="actions">
		<button type="button" class="primary create" aria-haspopup="menu" onclick={(e) => openMenu('Create', createEntries(), e.currentTarget)}><PIcon name="plus" /> Create</button>
	</div>
</div>

<div class="filters">
	<input type="search" aria-label="Search services" placeholder="Search services" bind:value={q} />
	<select aria-label="Type" bind:value={type}><option value="all">All types</option><option value="app">Applications</option><option value="data">Databases</option></select>
	<select aria-label="Sort by" bind:value={sort}><option value="recent">Recently deployed</option><option value="name">Name</option><option value="state">State</option></select>
</div>

{#if list.length}
	<ul class="grid" role="list">
		{#each list as s (s.name)}
			<li data-card={s.name} class:failed={s.state === 'failed'} oncontextmenu={(e) => { e.preventDefault(); serviceMenu(s.name, e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : e.currentTarget, e.currentTarget.querySelector<HTMLElement>('[data-open]')); }}>
				<CardFace {s} />
			</li>
		{/each}
	</ul>
{:else}
	<div class="none">
		<p><b>No service matches.</b></p>
		<p>Try another word or type.</p>
		<button type="button" onclick={() => { q = ''; type = 'all'; }}>Clear the filters</button>
	</div>
{/if}

<style>
	.create {
		gap: 0.375rem;
	}
	.filters {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-bottom: 1.125rem;
	}
	input,
	select {
		min-height: var(--target);
		padding-block: 0.25rem;
		padding-left: 0.75rem;
		font: inherit;
		color: var(--text);
		background-color: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	input {
		flex: 1 1 16rem;
		min-width: 0;
		padding-right: 0.75rem;
	}
	select {
		flex: 0 1 13rem;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 17rem), 1fr));
		gap: 1.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		position: relative;
		min-width: 0;
		padding: 0.875rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	li:hover {
		border-color: var(--field);
	}
	li.failed {
		border-color: var(--red);
	}
	.none {
		padding: 2.5rem 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		text-align: center;
	}
	.none p {
		margin: 0 0 0.375rem;
		color: var(--muted);
	}
	@media (max-width: 56.24rem) {
		select {
			flex: 1 1 8rem;
		}
	}
</style>
