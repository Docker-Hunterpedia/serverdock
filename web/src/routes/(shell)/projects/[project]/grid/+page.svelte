<script lang="ts">
	import Filters from '../../../../../lib/Filters.svelte';
	// Every service of a project as cards to search, filter and sort: all the canvas shows, without the canvas (plan 0051 D2).
	import CardFace from '../../../../../lib/CardFace.svelte';
	import { menuAsked, openMenu } from '../../../../../lib/menupop.svelte';
	import { getProject } from '../../../../../lib/project.svelte';
	import { tick } from 'svelte';
	import { absolute } from '../../../../../lib/time';
	import { screen } from '../../../../../lib/screen.svelte';
	import { filterServices, hasFailed, type Sort, type Type } from '../../../../../lib/gridfilter';
	import { isAdmin } from '../../../../../lib/me.svelte';
	import type { Service } from '../../../../../lib/services';

	const ctx = getProject();
	let q = $state('');
	let type: Type = $state('all');
	let sort: Sort = $state('recent');
	let search: HTMLInputElement | undefined = $state();
	/** The button goes with the filters, so the search field takes its focus. */
	async function clear() {
		[q, type] = ['', 'all'];
		await tick();
		search?.focus();
	}
	const list = $derived(filterServices(ctx.list, q, type, sort));
	const usesOf = (name: string) => ctx.links.filter((l) => l.from === name);

	function context(e: MouseEvent, s: Service) {
		menuAsked(e);
		const li = e.currentTarget as HTMLElement;
		openMenu(`Actions for ${s.name}`, ctx.menu!(s), e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : li, li.querySelector<HTMLElement>('[data-open]'));
	}
</script>

<h2 class="sr">Services</h2>
{#if ctx.list.length === 0}
	<p class="note">There is nothing here yet. {isAdmin() ? 'Use Create to add a service.' : 'An administrator creates services.'}</p>
{:else}
	<div class="filters">
		<!-- .field: the look of the app's fields; the name is on each control. -->
		<div class="field find"><input type="search" aria-label="Search services" placeholder="Search services" bind:value={q} bind:this={search} /></div>
		<Filters active={type === 'all' ? 0 : 1}>
		<div class="field"><select aria-label="Type" bind:value={type}><option value="all">All types</option><option value="app">Applications</option><option value="data">Databases</option></select></div>
		<div class="field sort"><select aria-label="Sort by" bind:value={sort}><option value="recent">Recently deployed</option><option value="name">Name</option><option value="state">State</option></select></div>
		</Filters>
	</div>
	<p class="sr" role="status">{list.length} of {ctx.list.length} services shown</p>
	<!-- A phone's cards do not each say when their state was read: it is said once. -->
	{#if !screen.wide}<p class="read">Read <time datetime={new Date(ctx.loadedAt).toISOString()}>{absolute(new Date(ctx.loadedAt)).slice(11)}</time></p>{/if}
	{#if list.length}
		<ul class="grid" role="list" data-testid="project-grid">
			{#each list as s (s.service)}
				<li data-service={s.name} class={{ failed: hasFailed(s) }} oncontextmenu={(e) => context(e, s)}>
					<CardFace {s} compact={!screen.wide} uses={usesOf(s.name)} now={ctx.loadedAt} menu={ctx.menu!} />
				</li>
			{/each}
		</ul>
	{:else}
		<div class="none">
			<p><b>No service matches.</b> Try another word or type.</p>
			<button type="button" onclick={clear}>Clear the filters</button>
		</div>
	{/if}
{/if}

<style>
	.filters {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-bottom: 1.125rem;
	}
	.filters > .field {
		flex: 0 1 13rem;
		min-width: 0;
		margin: 0;
	}
	.filters > .find {
		flex: 1 1 16rem;
	}
	.field :is(input, select) {
		width: 100%;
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
		padding: 2rem 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		text-align: center;
	}
	@media (max-width: 56.24rem) {
		.filters > .field {
			flex: 1 1 8rem;
		}
		/* Wide enough for "Recently deployed". */
		.filters > .sort {
			flex: 2 1 12rem;
		}
		.filters > .find {
			flex: 1 1 0;
		}
		.read {
			margin: -0.5rem 0 var(--gap);
			color: var(--faint);
			font-size: 0.8125rem;
		}
		.grid {
			gap: var(--gap);
		}
		.grid > li {
			padding: 0.875rem;
		}
	}
</style>
