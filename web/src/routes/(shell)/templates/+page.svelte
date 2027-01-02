<script lang="ts">
	import { reveal } from '../../../lib/reveal';
	// The catalog that comes with ServerDock, and the projects installed from it. Nothing is fetched from anywhere else.
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { ApiError, runAction } from '../../../lib/api';
	import AppIcon from '../../../lib/AppIcon.svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import { engineLabel } from '../../../lib/databases';
	import { takeListNotice } from '../../../lib/flow.svelte';
	import { entries, type Catalog } from '../../../lib/templates';

	let catalog: Catalog | undefined = $state();
	let alert: string | null = $state(null);
	let status = $state('');
	let query = $state('');
	const INSTALLED = 'installed';
	let category = $state('');
	// The catalog is long: this many cards, and more on request.
	const PAGE = 60;
	let limit = $state(PAGE);
	/** Ours, which are tested, come first; then by name. */
	const templates = $derived(entries(catalog).toSorted((a, b) => Number(b.origin === 'serverdock') - Number(a.origin === 'serverdock') || a.name.localeCompare(b.name)));
	const of = (id: string) => templates.find((t) => t.id === id);
	const categories = $derived([...new Set(templates.map((t) => t.category))].sort());
	const q = $derived(query.trim().toLowerCase());
	const shown = $derived(templates.filter((t) => (!category || t.category === category) && `${t.name} ${t.summary} ${t.category}`.toLowerCase().includes(q)));
	const installed = $derived((catalog?.installed ?? []).filter((i) => `${i.project} ${of(i.template)?.name ?? i.template}`.toLowerCase().includes(q)));
	const waiting = $derived((catalog?.installed ?? []).filter((i) => i.account === 'unclaimed'));
	const show = (c: string) => {
		category = c;
		limit = PAGE;
	};
	const project = $derived(page.url.searchParams.get('project') ?? '');
	const to = (id: string) => `/templates/${id}${project ? `?project=${encodeURIComponent(project)}` : ''}`;

	onMount(() => {
		status = takeListNotice().message;
		runAction<Catalog>('templates.list').then(
			(c) => (catalog = c),
			(err) => (alert = err instanceof ApiError ? err.message : 'The templates could not be read.')
		);
	});
</script>

<svelte:head>
	<title>Templates · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Templates</PageHeading>
		<p class="sub">Ready apps. Choose one, give it a name, and ServerDock sets up its services, database and passwords.</p>
	</div>
</div>

<Alerts error={alert} {status} />

{#if waiting.length}
	<p class="wait"><StatusIcon name="warn" /> The first account is not claimed yet: {#each waiting as i, n (i.project)}{n ? ', ' : ''}<a href="/templates/installed/{i.project}">finish the setup of {i.project}</a>{/each}.</p>
{/if}

<section aria-labelledby="catalog-title">
	<h2 id="catalog-title">All templates {#if catalog}<span class="n">{templates.length}</span>{/if}</h2>
	{#if !catalog}
		{#if !alert}<p class="note">Loading…</p>{/if}
	{:else}
		<label class="sr" for="tpl-q">Search templates</label>
		<input id="tpl-q" class="search big" type="search" placeholder="Search {templates.length} templates" bind:value={query} oninput={() => (limit = PAGE)} autocomplete="off" spellcheck="false" />
		<ul class="chips" role="list" aria-label="Categories" {@attach reveal}>
			<li><button type="button" class="chip" aria-pressed={!category} onclick={() => show('')}>All</button></li>
			{#if catalog.installed.length}<li><button type="button" class="chip" aria-pressed={category === INSTALLED} onclick={() => show(INSTALLED)}>Installed {catalog.installed.length}</button></li>{/if}
			{#each categories as c (c)}<li><button type="button" class="chip" aria-pressed={category === c} onclick={() => show(category === c ? '' : c)}>{c}</button></li>{/each}
		</ul>
		{#if category === INSTALLED}
		<ul class="grid" role="list">
			{#each installed as i (i.project)}
				{const t = $derived(of(i.template))}
				{const newer = $derived(Number(t?.version) > Number(i.version))}
				<li class="tile">
					<h3><AppIcon id={i.template} name={t?.name ?? i.template} logo={t?.logo} /><span><a href="/templates/installed/{i.project}">{i.project}</a><small>{t?.name ?? i.template}</small></span></h3>
					<p class="state">
						{#if i.account === 'unclaimed'}<StatusIcon name="warn" /> The first account is not claimed yet
						{:else if !t}<span aria-hidden="true">◌</span> No more updates come
						{:else if newer}<StatusIcon name="info" /> Update available
						{:else}<StatusIcon name="ok" /> Up to date{/if}
					</p>
					<div class="do">
						<a class={i.account === 'unclaimed' || newer ? 'primary' : 'button'} href="/templates/installed/{i.project}">{i.account === 'unclaimed' ? 'Finish setup' : newer ? 'Update' : 'Manage'}<span class="sr"> {i.project}</span></a>
						<a class="button" href="/projects/{i.project}">Open project<span class="sr"> {i.project}</span></a>
					</div>
				</li>
			{/each}
		</ul>
		{:else}
		<ul class="grid" role="list">
			{#each shown.slice(0, limit) as t (t.id)}
				<li class="tile tpl">
					<AppIcon id={t.id} name={t.name} logo={t.logo} />
					<div class="txt">
						<h3><a href={to(t.id)}>{t.name}</a> {#if t.app_version}<code>{t.app_version}</code>{/if}</h3>
						<p class="what">{t.summary}</p>
						<p class="tags">{t.category}{#if t.databases?.length}{' · '}{t.databases.map((d) => engineLabel(d.engine)).join(', ')}{/if}{#if t.needs.https}{' · '}Needs a domain{/if}{#if t.origin === 'serverdock'}{' · '}Tested{/if}</p>
					</div>
				</li>
			{/each}
		</ul>
		{#if shown.length > limit}<button type="button" class="morebtn" onclick={() => (limit += PAGE)}>Show more ({shown.length - limit} left)</button>{/if}
		{/if}
		<p class="note" role="status">{(category === INSTALLED ? installed : shown).length ? (q ? `${(category === INSTALLED ? installed : shown).length} found.` : '') : 'No template matches.'}</p>
		<p class="small">Something else? <a href="/compose{project ? `?project=${encodeURIComponent(project)}` : ''}">Import a Compose file</a>.</p>
	{/if}
</section>

<style>
	section {
		margin: 0 0 1.75rem;
	}
	section > h2 {
		margin: 0 0 0.75rem;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 18rem), 1fr));
		gap: 1rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.tile {
		display: flex;
		flex-direction: column;
		gap: 0.875rem;
		min-width: 0;
		padding: 1.125rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		overflow-wrap: anywhere;
	}
	.tile:hover {
		border-color: var(--field);
	}
	.n,
	h3 code,
	.tags {
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 500;
	}
	.big {
		display: block;
		width: 100%;
		max-width: none;
		min-height: 3rem;
		font-size: 1rem;
	}
	.chips {
		margin: 0.75rem 0 1rem;
	}
	@media (max-width: 56.25rem) {
		/* One row that scrolls sideways. */
		.chips {
			flex-wrap: nowrap;
			overflow-x: auto;
		}
		.chips li {
			flex: none;
		}
	}
	/* One template: the whole card opens it. */
	.tpl {
		position: relative;
		flex-direction: row;
		padding: 0.875rem;
	}
	.tpl h3 {
		flex-wrap: wrap;
		gap: 0 0.5rem;
	}
	.tpl a {
		text-decoration: none;
	}
	.tpl a::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: 0.75rem;
	}
	.tpl a:focus-visible {
		outline: none;
	}
	.tpl a:focus-visible::after {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.txt {
		display: grid;
		align-content: start;
		gap: 0.25rem;
		min-width: 0;
	}
	h3 {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		margin: 0;
		font-size: 1rem;
		line-height: 1.3;
	}
	h3 a {
		text-decoration-color: transparent;
	}
	h3 a:hover {
		text-decoration-color: currentColor;
	}
	small {
		display: block;
		color: var(--faint);
		font-size: 0.75rem;
		font-weight: 500;
	}
	.tile p {
		margin: 0;
	}
	.wait {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.5rem;
	}
	.morebtn {
		display: block;
		margin: 1rem auto 0;
	}
	.what {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		color: var(--muted);
	}
	.state {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.do {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: auto;
	}
</style>
