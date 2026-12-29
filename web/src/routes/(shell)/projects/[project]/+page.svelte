<script lang="ts">
	// One project (or one of its environments): its services on a board, with a line from each one to those it uses (projects.links
	// reads that from their variables). Read on load and by Refresh; no polling. A project that is new has no service yet, and is
	// saved nowhere until it has one.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import EnvironmentSwitcher from '../../../../lib/EnvironmentSwitcher.svelte';
	import Icon from '../../../../lib/Icon.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import RestoreHold from '../../../../lib/RestoreHold.svelte';
	import type { ProjectRef } from '../../../../lib/environments';
	import NewKinds from '../../../../lib/NewKinds.svelte';
	import ServiceCard from '../../../../lib/ServiceCard.svelte';
	import { runAction } from '../../../../lib/api';
	import { columnsOf, curve, type Link } from '../../../../lib/projectgraph';
	import { isAdmin } from '../../../../lib/me.svelte';
	import { previewNumber } from '../../../../lib/previews';
	import { screen } from '../../../../lib/screen.svelte';
	import { listProjectRefs, listServices, loadErrorMessage, type Service } from '../../../../lib/services';

	const project = page.params.project ?? '';
	let services: Service[] | undefined = $state();
	let ref: ProjectRef | undefined = $state();
	let known = $state(true);
	let loadedAt = $state(Date.now());
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		status = announce ? 'Refreshing…' : '';
		try {
			const [list, refs] = await Promise.all([listServices(c.signal), listProjectRefs(c.signal)]);
			if (c !== ctrl) return;
			services = list.filter((s) => s.project === project);
			ref = refs.find((r) => r.name === project);
			known = !!ref || services.length > 0;
			if (services.length > 1) void loadLinks(c);
			loadedAt = Date.now();
			status = announce ? `Updated. ${services.length} ${services.length === 1 ? 'service' : 'services'}.` : '';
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
	/** The lines are an extra: when they cannot be read the board says so, and is there all the same. */
	async function loadLinks(c: AbortController) {
		try {
			const out = await runAction<{ links: Link[]; unread: string[] }>('projects.links', { project }, c.signal);
			if (c === ctrl) [links, unread, linksFailed] = [out.links, out.unread, false];
		} catch {
			if (c === ctrl) [links, unread, linksFailed] = [[], [], true];
		}
	}
	onMount(() => void load(false));
	onDestroy(() => ctrl?.abort());

	const list = $derived(services ?? []);
	const held = $derived(list.filter((s) => s.restore_held).map((s) => s.service));
	const base = $derived(ref?.environment_of || project);
	const server = $derived(list[0]?.server && list[0].server !== 'local' ? list[0].server : '');
	const fresh = $derived(!known && isAdmin() && page.url.searchParams.has('new') && /^[a-z][a-z0-9-]{0,29}$/.test(project));
	const newHref = $derived(`/services/new?project=${encodeURIComponent(project)}`);
	async function heldDone(message: string) {
		await load(false);
		status = message;
		await tick();
		alerts?.focusStatus();
	}
	async function heldFailed(e: unknown) {
		const msg = await loadErrorMessage(e);
		if (msg === undefined) return;
		status = '';
		error = msg;
		await tick();
		alerts?.focus();
	}

	// ---- the lines between the cards -------------------------------------------------
	let links: Link[] = $state.raw([]);
	let unread: string[] = $state.raw([]);
	let linksFailed = $state(false);
	const byName = $derived(new Map(list.map((s) => [s.name, s])));
	const plan = $derived(columnsOf(list.map((s) => s.name), links));
	const usesOf = (name: string) => links.filter((l) => l.from === name && byName.has(l.to));
	let map: HTMLElement | undefined = $state();
	let lines: { key: string; from: string; to: string; d: string; x: number; y: number }[] = $state.raw([]);
	/** The card under the pointer or with the focus: its lines stand out. */
	let hot = $state('');
	function measure() {
		if (!map) return;
		const o = map.getBoundingClientRect();
		const box = (name: string) => {
			const r = map!.querySelector(`[data-service="${name}"]`)?.getBoundingClientRect();
			return r && { left: r.left - o.left, right: r.right - o.left, top: r.top - o.top, bottom: r.bottom - o.top };
		};
		lines = links.flatMap((l) => {
			const [a, b] = [box(l.from), box(l.to)];
			return a && b ? [{ key: `${l.from}>${l.to}`, from: l.from, to: l.to, ...curve(a, b) }] : [];
		});
	}
	$effect(() => {
		void plan;
		if (!map) return;
		const ro = new ResizeObserver(measure);
		ro.observe(map);
		for (const el of map.querySelectorAll('[data-service]')) ro.observe(el);
		return () => ro.disconnect();
	});
</script>

<svelte:head>
	<title>{project} · Projects · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/">Projects</a>{#if ref?.environment_of}{' '}/ {base}{/if}</p>
		<PageHeading>{known || fresh ? project : 'Project not found'}</PageHeading>
		{#if services && fresh}<p class="sub">New project. It is saved with its first service.</p>{/if}
		{#if services && known}<p class="sub">{list.length} {list.length === 1 ? 'service' : 'services'}{#if ref?.environment}{' · '}{ref.environment}{#if ref.environment_of}{' '}of {base}{/if}{/if}{#if server}{' · '}on {server}{/if}</p>{/if}
		{#if !screen.wide && ref?.environment && !previewNumber(ref.environment)}<EnvironmentSwitcher {project} current={ref.environment} />{/if}
	</div>
	{#if known}
		<div class="actions">
			<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
			<a class="button" href="/projects/{encodeURIComponent(project)}/networks">Networks</a>
			{#if isAdmin()}<a class="button" href="/services/clone?project={encodeURIComponent(project)}">Copy project</a><a class="primary" href={newHref}><Icon name="plus" /> Create service</a>{/if}
		</div>
	{/if}
</div>

<Alerts {error} {status} bind:this={alerts} />

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the project. Use Refresh to try again.</p>
{:else if !services}
	<p class="note">Loading the project…</p>
{:else if fresh}
	<div class="board">
		<h2 class="first">What do you want to add first?</h2>
		<NewKinds {project} />
		<p class="note">Or start from <a href="/templates">a template</a>. You can add more services to {project} later.</p>
	</div>
{:else if !known}
	<p>There is no project called <code>{project}</code>. It may have been deleted.</p>
	<p><a class="button" href="/">Back to your projects</a></p>
{:else}
	{#if held.length}<RestoreHold refs={held} done={heldDone} failed={heldFailed} />{/if}
	<div class="board">
		{#snippet card(s: Service)}
			<li data-service={s.name} onpointerenter={() => (hot = s.name)} onpointerleave={() => (hot = '')} onfocusin={() => (hot = s.name)} onfocusout={() => (hot = '')}><ServiceCard {s} uses={usesOf(s.name)} now={loadedAt} /></li>
		{/snippet}
		{#if screen.wide && plan.columns.length > 1}
			<div class="scroll">
				<div class="map" bind:this={map} data-testid="project-map">
					<svg aria-hidden="true" focusable="false">
						{#each lines as l (l.key)}<g class={{ hot: hot === l.from || hot === l.to }}><path d={l.d} /><circle cx={l.x} cy={l.y} r="4" /></g>{/each}
					</svg>
					{#each plan.columns as col, i (i)}
						<ul role="list">{#each col as n (n)}{@render card(byName.get(n)!)}{/each}</ul>
					{/each}
				</div>
			</div>
		{/if}
		<ul role="list" class="grid" data-testid="project-services">
			{#each screen.wide && plan.columns.length > 1 ? plan.alone.map((n) => byName.get(n)!) : list as s (s.service)}{@render card(s)}{/each}
			{#if isAdmin()}<li class="add"><a href={newHref}><Icon name="plus" /> {list.length ? 'Create service' : 'Add the first service'}</a></li>{/if}
		</ul>
		{#if list.length === 0 && !isAdmin()}<p class="note">There is nothing here yet. An administrator creates services.</p>{/if}
		{#if linksFailed}<p class="legend">The connections between the services could not be read</p>
		{:else if links.length}<p class="legend">Connections are read from each app's variables{#if unread.length}. Not known for {unread.join(', ')}{/if}</p>
		{:else if unread.length}<p class="legend">Connections are not known for {unread.join(', ')}: the variables cannot be read</p>{/if}
	</div>
{/if}

<style>
	/* A board of dots holds the cards of the services. */
	.board {
		padding: min(1.5rem, 4vw);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: radial-gradient(var(--line-2) 1px, transparent 1px) 0 0 / 1.25rem 1.25rem;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		min-width: 0;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 18rem), 1fr));
		gap: 1rem;
	}
	/* One column per step of "uses"; the lines run in the space between the columns, under the cards. */
	.scroll {
		margin: 0 0 1.5rem;
		overflow-x: auto;
	}
	.map {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: safe center;
		gap: clamp(3.5rem, 6vw, 6rem);
		min-width: 100%;
		padding: 0.5rem 0.75rem;
	}
	.map ul {
		display: grid;
		gap: 1.5rem;
		flex: 0 1 19rem;
		min-width: 14rem;
	}
	.map li {
		position: relative;
	}
	svg {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		pointer-events: none;
	}
	path,
	circle {
		fill: none;
		stroke: var(--field);
		stroke-width: 1.5;
	}
	path {
		stroke-dasharray: 5 4;
	}
	circle {
		fill: var(--bg);
	}
	.hot path,
	.hot circle {
		stroke: var(--text);
		stroke-width: 2;
	}
	.legend {
		margin: 1rem 0 0;
		color: var(--faint);
		font-size: 0.75rem;
		text-align: right;
	}
	.first {
		margin: 0 0 1rem;
		font-size: 1.125rem;
	}
	.add a {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
		height: 100%;
		min-height: 9rem;
		border: 1px dashed var(--field);
		border-radius: 0.625rem;
		background: var(--bg);
		color: var(--muted);
		font-weight: 550;
		text-decoration: none;
	}
	.add a:hover {
		color: var(--text);
		border-color: var(--text);
	}
</style>
