<script lang="ts">
	// Your projects: the cards, their search and filters. What needs a person is on Home; a card only counts its own.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Empty from '../../../lib/Empty.svelte';
	import Icon from '../../../lib/Icon.svelte';
	import NewProject from '../../../lib/NewProject.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ProjectCard from '../../../lib/ProjectCard.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	import ViewToggle from '../../../lib/ViewToggle.svelte';
	import { reveal } from '../../../lib/reveal';
	import { screen } from '../../../lib/screen.svelte';
	import type { ProjectRef } from '../../../lib/environments';
	import { listProjectRefs } from '../../../lib/services';
	import { can, isAdmin } from '../../../lib/me.svelte';
	import { getUsage, type Top } from '../../../lib/overview';
	import { groupProjects } from '../../../lib/projects';
	import { attentionOf, listServices, loadErrorMessage, type Service } from '../../../lib/services';
	import { isDeploying } from '../../../lib/serviceslist';
	import { projectUse } from '../../../lib/usage';

	const admin = isAdmin();
	let services: Service[] | undefined = $state();
	let refs: ProjectRef[] = $state.raw([]);
	let usage: Top | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let loadedAt = $state('');
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	/** A courtesy call: the cards show without it. */
	const soft = <T,>(action: string, fn: () => Promise<T>) =>
		can(action)
			? fn().catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				})
			: Promise.resolve(undefined);

	// Loads on navigation and by Refresh only: no polling, no timers.
	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		status = announce ? 'Refreshing the projects…' : '';
		try {
			const [list, prj, use] = await Promise.all([listServices(c.signal), soft('projects.list', () => listProjectRefs(c.signal)), soft('metrics.top', () => getUsage(c.signal))]);
			if (c !== ctrl) return;
			services = list;
			refs = prj ?? [];
			usage = use;
			loadedAt = new Date().toISOString();
			status = announce ? `Updated. ${count(projects.length, 'project')}, ${count(list.length, 'service')}.` : '';
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			services = undefined;
			status = '';
			error = msg;
			await tick();
			alerts?.focus();
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	onMount(() => void load(false));
	onDestroy(() => ctrl?.abort());

	let newProject: NewProject | undefined = $state();
	let query = $state('');
	type Show = 'all' | 'deploying' | 'attention';
	let show: Show = $state('all');
	const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`;
	const projects = $derived(groupProjects(services ?? [], (s) => attentionOf(s).length > 0, refs));
	const chips = $derived([
		{ key: 'all' as Show, label: 'All', n: projects.length },
		{ key: 'deploying' as Show, label: 'Deploying', n: projects.filter((p) => p.services.some(isDeploying)).length },
		{ key: 'attention' as Show, label: 'Needs attention', n: projects.filter((p) => p.bad > 0).length }
	]);
	const q = $derived(query.trim().toLowerCase());
	const shown = $derived(
		projects.filter((p) => (show === 'all' || (show === 'deploying' ? p.deploying > 0 : p.bad > 0)) && (q === '' || p.name.toLowerCase().includes(q) || p.title.toLowerCase().includes(q) || p.services.some((s) => `${s.name} ${s.image_ref} ${s.domains?.map((d) => d.name).join(' ') ?? ''}`.toLowerCase().includes(q))))
	);
</script>

<svelte:head>
	<title>Projects · ServerDock</title>
</svelte:head>

{#if admin}<NewProject bind:this={newProject} taken={projects.map((p) => p.name)} />{/if}

<div class="head">
	<div>
		<PageHeading>Your projects</PageHeading>
	</div>
	<div class="actions">
		<RefreshButton onclick={() => !loading && load(true)} busy={loading} />
		{#if admin}
			{#if screen.wide}<a class="button" href="/compose"><Icon name="import" />Import a Compose file</a>{/if}
			<button type="button" class="primary" onclick={() => newProject?.open()}><Icon name="plus" /> Create project</button>
			{#if !screen.wide}<a class="button beside" href="/compose" title="Import a Compose file"><Icon name="import" /><span class="sr">Import a Compose file</span></a>{/if}
		{/if}
	</div>
</div>

<Alerts {error} {status} bind:this={alerts} />

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the projects. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the projects…</p>
{:else if services.length === 0}
	<Empty icon="overview" testid="empty-card">
		<h2>No services yet</h2>
		{#if admin}
			<p>Deploy an image and ServerDock runs it, checks it is healthy and updates it without taking it offline.</p>
			<p><button type="button" class="primary" onclick={() => newProject?.open()}>Create your first project</button></p>
		{:else}
			<p>There is nothing to run yet. An administrator creates services.</p>
		{/if}
	</Empty>
{:else}
	<div class="toolbar" role="group" aria-label="Filter projects">
		<label class="sr" for="proj-q">Search projects and services</label>
		<input class="search" id="proj-q" type="search" placeholder="Search projects and services" bind:value={query} autocomplete="off" spellcheck="false" />
		<ul class="chips" role="list" {@attach reveal}>
			{#each chips as c (c.key)}
				<li><button type="button" class="chip" aria-pressed={show === c.key} onclick={() => (show = c.key)}>{c.label}{' '}<span class="n">{c.n}</span></button></li>
			{/each}
		</ul>
		<div class="right"><ViewToggle /></div>
	</div>
	<p class="sr" role="status">{q || show !== 'all' ? `Showing ${shown.length} of ${count(projects.length, 'project')}` : ''}</p>
	<ul class="grid" role="list" data-testid="projects">
		{#each shown as p (p.name)}<li><ProjectCard {p} now={Date.parse(loadedAt)} use={projectUse(usage, p.refs)} /></li>{/each}
	</ul>
	{#if shown.length === 0}<p class="note">No project matches. <button type="button" class="link" onclick={() => ((query = ''), (show = 'all'))}>Clear the filter</button></p>{/if}
{/if}

<style>
	.right {
		margin-left: auto;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 19rem), 1fr));
		gap: 0.75rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	@media (max-width: 56.24rem) {
		.head .actions > .beside {
			flex: 0 0 var(--target);
			padding: 0;
		}
	}
</style>
