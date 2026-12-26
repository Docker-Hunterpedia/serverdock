<script lang="ts">
	import { screen } from '../../../lib/screen.svelte';
	// The Docker page (plan 0022): what Docker holds on this server, ServerDock's or not. Four tabs share one read;
	// the lists are read-only, and clean-up opens a preview dialog (PruneDialog) that needs a fresh two-factor code.
	import { onDestroy, onMount, untrack, type Snippet } from 'svelte';
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { setStepUpHandler } from '../../../lib/api';
	import AgentOld from '../../../lib/AgentOld.svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import { DockerData, provideDocker } from '../../../lib/dockerdata.svelte';
	import { modeText, utcTime } from '../../../lib/docker';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ServerSelect from '../../../lib/ServerSelect.svelte';
	import PruneDialog from '../../../lib/PruneDialog.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';

	let { children }: { children: Snippet } = $props();
	const data = new DockerData();
	provideDocker(data);
	let prune: PruneDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let alerts: Alerts | undefined = $state();

	data.openPrune = (kind) => void prune?.open(kind);
	onMount(() => {
		setStepUpHandler((why, verb) => stepUp!.ask(why || 'to remove from Docker', verb || 'Remove'));
	});
	beforeNavigate(() => prune?.close());
	const server = $derived(page.url.searchParams.get('server') ?? '');
	const query = $derived(server ? `?server=${encodeURIComponent(server)}` : '');
	$effect(() => {
		const s = server;
		untrack(() => data.show(s));
	});
	const choose = (s: string) => goto(`${page.url.pathname}${s ? `?server=${encodeURIComponent(s)}` : ''}`, { reset: false });
	onDestroy(() => {
		data.stop();
		setStepUpHandler(undefined);
	});

	const current = $derived(page.url.pathname.split('/')[2]);
	const tabs = $derived([
		['containers', 'Containers', data.inv?.containers_info],
		['images', 'Images', data.inv?.images_info],
		['volumes', 'Volumes', data.inv?.volumes_info],
		['networks', 'Networks', data.inv?.networks_info]
	] as const);
	const count = (i: { total: number; failed?: boolean } | undefined) => (i && !i.failed ? ` (${i.total})` : '');

	async function refresh() {
		data.status = 'Reading Docker…';
		// Another server may have been chosen meanwhile: then this read says nothing.
		if (await data.load(true)) data.status = data.loadError ? '' : 'Read again.';
	}
	async function done() {
		if (await data.load(true)) data.status = data.loadError ? '' : 'The lists were read again.';
	}
</script>

<svelte:head>
	<title>Docker · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">Infrastructure</p>
		<PageHeading>Docker</PageHeading>
		<p class="sub">{!server ? 'Everything Docker runs on this server, including what ServerDock did not create' : `Docker on ${server}`}{data.inv ? ` · Read at ${utcTime(data.inv.sampled_at)}` : ''}</p>
	</div>
	<div class="actions"><a class="button" href="/adopt">Adopt running containers</a><button type="button" onclick={refresh} aria-disabled={data.loading ? 'true' : undefined}>Refresh</button></div>
</div>

<!-- On a wide screen the servers are beside the page. -->
{#if !screen.wide}<ServerSelect id="docker-server" value={server} {choose} />{/if}
{#if server && data.inv}<p class="note" data-testid="docker-mode"><span aria-hidden="true">◌</span> <span>{modeText(server, data.inv.mode)}</span></p>{/if}

<p class="note"><span aria-hidden="true">◌</span> <span><b>Read-only.</b> ServerDock removes something here only when you review it, tick it, and confirm with a two-factor code. Its daily cleanup never touches what ServerDock did not create.</span></p>

<Alerts error={data.loadError} status={data.status} bind:this={alerts} />
{#if server && data.agentOld}<AgentOld {server} />{/if}

<nav aria-label="Docker resources" class="tabstrip">
	<ul role="list">
		{#each tabs as [key, label, info] (key)}
			<li><a href="/docker/{key}{query}" aria-current={current === key ? 'page' : undefined}>{label}{count(info)}</a></li>
		{/each}
	</ul>
</nav>

{#if data.inv === undefined && !data.loadError}
	<p>Loading…</p>
{:else if data.inv}
	{@render children()}
{/if}

<PruneDialog bind:this={prune} server={data.server} onDone={done} />
<StepUpDialog bind:this={stepUp} />

<style>
	:global(.dk-fld) {
		display: grid;
		/* a flex item never narrower than its content by default: the 20 rem filter box pushed a 320 px phone sideways */
		min-width: 0;
		max-inline-size: 100%;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.25rem;
		font-size: 0.8125rem;
		font-weight: 600;
	}
	:global(.dk-fld label) {
		font-weight: 600;
	}
	:global(.dk-fld input),
	:global(.dk-fld select) {
		font: inherit;
		font-weight: 400;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		padding: 0.5rem 0.75rem;
		min-height: var(--target);
	}
	:global(.dk-fld input) {
		inline-size: 20rem;
		max-inline-size: 100%;
	}
	:global(.dk-note) {
		margin: 0;
		color: var(--faint);
		font-size: 0.875rem;
	}
	:global(.dk-sep) {
		margin-inline-start: 1rem;
	}
	:global(.panel small),
	:global(.cards small) {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.note {
		display: flex;
		gap: 0.625rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		padding: 0.75rem 1rem;
		background: var(--surface-soft);
	}
</style>
