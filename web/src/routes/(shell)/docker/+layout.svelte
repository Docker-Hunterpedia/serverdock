<script lang="ts">
	import { reveal } from '../../../lib/reveal';
	import CleanupMenu from '../../../lib/CleanupMenu.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	import { screen } from '../../../lib/screen.svelte';
	// The Docker page (plan 0022): what Docker holds on this server, ServerDock's or not. Four tabs share one read;
	// the lists are read-only, and "Clean up" opens a preview dialog (PruneDialog).
	import { onDestroy, untrack, type Snippet } from 'svelte';
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import AgentOld from '../../../lib/AgentOld.svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import { DockerData, provideDocker } from '../../../lib/dockerdata.svelte';
	import { modeText, utcTime } from '../../../lib/docker';
	import Icon from '../../../lib/Icon.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ServerSwitcher from '../../../lib/ServerSwitcher.svelte';
	import PruneDialog from '../../../lib/PruneDialog.svelte';

	let { children }: { children: Snippet } = $props();
	const data = new DockerData();
	provideDocker(data);
	let prune: PruneDialog | undefined = $state();
	let alerts: Alerts | undefined = $state();

	data.openPrune = (kind) => void prune?.open(kind);
	data.tabs = tabStrip;
	beforeNavigate(() => prune?.close());
	const server = $derived(page.url.searchParams.get('server') ?? '');
	const query = $derived(server ? `?server=${encodeURIComponent(server)}` : '');
	$effect(() => {
		const s = server;
		untrack(() => data.show(s));
	});
	onDestroy(() => {
		data.stop();
	});

	const current = $derived(page.url.pathname.split('/')[2]);
	const tabs = $derived([
		['containers', 'Containers', data.inv?.containers_info],
		['images', 'Images', data.inv?.images_info],
		['volumes', 'Volumes', data.inv?.volumes_info],
		['networks', 'Networks', data.inv?.networks_info]
	] as const);
	const containers = $derived(data.inv && !data.inv.containers_info.failed ? data.inv.containers_info : undefined);
	/** Counted only when the list is the whole of it. */
	const running = $derived(containers && !containers.truncated ? data.inv!.containers.filter((c) => ['running', 'restarting', 'paused'].includes(c.state)).length : undefined);

	async function refresh() {
		data.status = 'Reading Docker…';
		// Another server may have been chosen meanwhile: then this read says nothing.
		if (await data.load(true)) data.status = data.loadError ? '' : 'Read again.';
	}
	async function done() {
		if (await data.load(true)) data.status = data.loadError ? '' : 'The lists were read again.';
	}

	const READ_ONLY = 'nothing is removed until you review it, tick it and confirm. The daily cleanup never touches what ServerDock did not create.';
</script>

<svelte:head>
	<title>Docker · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Docker</PageHeading>
		{#if server}<p class="sub">Docker on {server}</p>{/if}
	</div>
	<div class="actions docker-acts"><RefreshButton onclick={refresh} busy={data.loading} /><a class="button" href="/adopt"><Icon name="link" />{screen.wide ? 'Adopt running containers' : 'Adopt containers'}</a>{#if data.inv}<CleanupMenu {data} />{/if}</div>
</div>

<ul class="counts docker-counts" role="list" aria-label="In numbers">
	{#if containers}
		<li><b>{containers.total}</b> {containers.total === 1 ? 'container' : 'containers'}</li>
		{#if running !== undefined}
			<li><span class={['dot', { ok: running }]} aria-hidden="true"></span><b>{running}</b> running</li>
			<li><span class="dot" aria-hidden="true"></span><b>{containers.total - running}</b> not running</li>
		{/if}
	{/if}
	{#if data.inv}<li>Read at {utcTime(data.inv.sampled_at)}</li>{/if}
</ul>

<!-- On a wide screen the switcher is in the header. -->
{#if !screen.wide}<ServerSwitcher />{/if}
{#if server && data.inv}<p class="note" data-testid="docker-mode"><span aria-hidden="true">◌</span> <span>{modeText(server, data.inv.mode)}</span></p>{/if}

<Alerts error={data.loadError} status={data.status} bind:this={alerts} />
{#if server && data.agentOld}<AgentOld {server} />{/if}

<!-- The tabs stand on the row of the list's filters, so the list draws them; without a list they stand alone. -->
{#snippet tabStrip()}
	<nav aria-label="Docker resources" class="tabstrip segmented" {@attach reveal}>
		<ul role="list">
			{#each tabs as [key, label, info] (key)}
				<li><a href="/docker/{key}{query}" aria-current={current === key ? 'page' : undefined}>{label}{#if info && !info.failed}{' '}<span class="n">{info.total}</span>{/if}</a></li>
			{/each}
		</ul>
	</nav>
{/snippet}

{#if data.inv === undefined}
	<div class="alone">{@render tabStrip()}</div>
	{#if !data.loadError}<p>Loading…</p>{/if}
{:else}
	{@render children()}
{/if}

<PruneDialog bind:this={prune} server={data.server} onDone={done} />

<style>
	/* One row of filters: a field with its word before it. */
	:global(.dk-fld) {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		/* a flex item never narrower than its content by default: the filter box pushed a 320 px phone sideways */
		min-width: 0;
		max-inline-size: 100%;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	:global(.dk-fld label) {
		font-weight: 500;
	}
	:global(.dk-fld input),
	:global(.dk-fld select) {
		font: inherit;
		font-weight: 400;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		padding: 0.25rem 0.75rem;
		min-height: var(--target);
		min-width: 0;
		max-width: 100%;
	}
	:global(.dk-fld input) {
		inline-size: 16rem;
		max-inline-size: 100%;
	}
	:global(.dk-note) {
		margin: 0;
		color: var(--faint);
		font-size: 0.875rem;
	}
	:global(.panel small),
	:global(.cards small) {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.alone {
		margin: 0 0 0.875rem;
	}
	/* A phone: "Adopt" and "Clean up" halve one row. */
	@media (max-width: 56.24rem) {
		.head .docker-acts > :is(a, :global(.clean)) {
			flex: 1 1 calc(50% - 0.5rem);
			min-width: 0;
		}
		.head .docker-acts > a {
			padding-inline: 0.5rem;
		}
	}
</style>
