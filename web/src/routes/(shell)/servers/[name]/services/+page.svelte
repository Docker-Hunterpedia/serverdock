<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	import { reveal } from '../../../../../lib/reveal';
	import RefreshButton from '../../../../../lib/RefreshButton.svelte';
	// The server's system services (plan 0049 S6). Each row offers only what the server says may be done to it.
	import { afterRunning } from '../../../../../lib/host/run.svelte';
	import { goto } from '$app/navigation';
	import { onDestroy, onMount } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import MenuButton, { type MenuEntry } from '../../../../../lib/MenuButton.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { runAction } from '../../../../../lib/api';
	import HostRun from '../../../../../lib/host/HostRun.svelte';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import { readServices, type HostService } from '../../../../../lib/host/jobs';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { loadErrorMessage } from '../../../../../lib/services';

	let list: HostService[] | undefined = $state();
	let more = $state(false);
	let error = $state('');
	let said = $state('');
	let loading = $state(false);
	let show = $state<'all' | 'important' | 'failed'>('important');
	let query = $state('');
	let run: HostRun | undefined = $state();
	let ctrl: AbortController | undefined;

	const FILTERS = [
		['important', 'Important', (u: HostService) => u.important],
		['failed', 'Failed', (u: HostService) => u.active === 'failed'],
		['all', 'All', () => true]
	] as const;
	const rows = $derived((list ?? []).filter((u) => FILTERS.find((f) => f[0] === show)![2](u) && `${u.name} ${u.description}`.toLowerCase().includes(query.trim().toLowerCase())));

	// How many are left is said a moment after the typing or the press, not at every letter.
	let count: ReturnType<typeof setTimeout> | undefined;
	function sayCount() {
		clearTimeout(count);
		said = '';
		count = setTimeout(() => list && (said = `${rows.length} ${rows.length === 1 ? 'service' : 'services'} shown.`), 600);
	}
	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		try {
			const out = await readServices(c.signal);
			if (c !== ctrl) return;
			list = out.services;
			more = out.more;
			error = '';
			if (announce) said = 'The list is up to date.';
		} catch (e) {
			if (c === ctrl) error = (await loadErrorMessage(e)) ?? '';
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	const on = $derived(srv.jobs?.state === 'on');
	let asked = false;
	$effect(() => {
		if (on && !asked) {
			asked = true;
			void load();
		}
	});
	onMount(() => {
		const f = new URLSearchParams(location.search).get('show');
		if (f === 'failed' || f === 'all') show = f;
	});
	let gone = false;
	onDestroy(() => {
		gone = true;
		ctrl?.abort();
		clearTimeout(count);
	});

	const stateWord = (u: HostService) => (u.active === 'active' ? (u.sub === 'exited' ? 'Done' : u.sub === 'waiting' ? 'Waiting' : 'Running') : u.active === 'failed' ? 'Failed' : u.active === 'activating' ? 'Starting' : u.active === 'deactivating' ? 'Stopping' : u.active === 'inactive' ? 'Stopped' : u.active);
	const boot = (u: HostService) => (/^enabled/.test(u.file_state ?? '') ? 'Yes' : /^(disabled|masked)/.test(u.file_state ?? '') ? 'No' : u.file_state === 'static' || u.file_state === 'indirect' ? 'When needed' : 'Not known');
	const short = (u: HostService) => u.name.replace(/\.service$/, '');

	const DOCKER = /^(docker|containerd)\.(service|socket)$/;
	const DOCK = /^serverdock\.service$/;
	function act(u: HostService, op: 'start' | 'stop' | 'restart') {
		const n = short(u);
		const verb = { start: 'Start', stop: 'Stop', restart: 'Restart' }[op];
		const happens =
			op === 'start'
				? `${n} is started.`
				: DOCKER.test(u.name)
					? op === 'stop'
						? 'Every app and database on this server stops, and stays stopped until Docker is started again.'
						: 'Every app and database on this server stops for a moment, then starts again.'
					: DOCK.test(u.name)
						? op === 'stop'
							? 'The dashboard goes away and only the server itself can start it again.'
							: 'The dashboard is away for about 10 seconds.'
						: op === 'stop'
							? `${n} stops, and what it does for this server stops with it.`
							: `${n} is away for a moment.`;
		run?.ask({
			title: `${verb} ${n} on this server?`,
			happens,
			warnings: [
				...(u.cuts_off && !DOCKER.test(u.name) && !DOCK.test(u.name) && op !== 'start' ? ['Docker or ServerDock needs it, so they stop or restart with it.'] : []),
				...(/^ssh/.test(u.name) && op === 'stop' ? ['New SSH connections are refused until it runs again. Keep another way to reach the server.'] : []),
				...(op === 'stop' && boot(u) !== 'Yes' ? ['It does not start by itself at the next start of the server.'] : [])
			],
			keeps: DOCKER.test(u.name) ? 'Volumes and databases are not changed.' : u.cuts_off ? undefined : 'Your apps keep running.',
			confirm: `${verb} ${n}`,
			danger: op === 'stop' || (op === 'restart' && DOCKER.test(u.name)),
			code: u.important ? 'recent' : undefined,
			ask: op !== 'start' || u.important,
			doing: `${{ start: 'Starting', stop: 'Stopping', restart: 'Restarting' }[op]} ${n}`,
			steps: [{ label: `${verb} it and check its state`, go: () => runAction<{ job: number }>(u.important ? 'host.service_control_important' : 'host.service_control', { unit: u.name, op }) }],
			done: op === 'stop' ? `${n} is stopped.` : `${n} is running.`,
			failed: `Its log may say why.`,
			onend: () => void (gone || load())
		});
	}
	const menu = (u: HostService): MenuEntry[] => {
		const acts: MenuEntry[] = [
			...(u.can_start && u.active !== 'active' ? [{ label: 'Start', onpick: () => act(u, 'start') }] : []),
			...(u.can_stop && u.active !== 'inactive' && u.active !== 'failed' ? [{ label: 'Stop', onpick: () => act(u, 'stop') }] : []),
			...(u.can_restart && u.active !== 'inactive' ? [{ label: 'Restart', onpick: () => act(u, 'restart') }] : [])
		];
		return [...acts, ...(acts.length ? (['separator'] as const) : []), { label: 'View log', onpick: () => void goto(`/servers/local/logs?unit=${encodeURIComponent(u.name)}`) }];
	};
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(() => void load()));
</script>

<svelte:head><title>Services · This server · ServerDock</title></svelte:head>

<JobsGate>
	<div class="tools">
		<label class="sr" for="unit-q">Search services</label>
		<input class="search" id="unit-q" type="search" placeholder="Search services" bind:value={query} oninput={sayCount} autocomplete="off" spellcheck="false" />
		<ul class="chips" role="list" aria-label="Show" {@attach reveal}>
			{#each FILTERS as [id, label, test] (id)}
				<li><button type="button" class="chip" aria-pressed={show === id} onclick={() => { show = id; sayCount(); }}>{label} <span class="n">{list ? list.filter(test).length : '…'}</span></button></li>
			{/each}
		</ul>
	</div>

	<Card id="units" title="System services" landmark={false}>
		{#snippet actions()}<RefreshButton onclick={() => !loading && load(true)} busy={loading} />{/snippet}
		<p class="sr" role="status">{said}</p>
		{#if error}<p role="alert"><StatusIcon name="error" /> {error}</p>{/if}
		{#if srv.jobs?.busy}<p class="note"><StatusIcon name="info" /> {srv.jobs.busy}</p>{/if}
		{#if list}
			<ResponsiveTable
				caption="System services"
				hideCaption
				cardsWhenTight
				columns={[
					{ key: 'name', label: 'Service' },
					{ key: 'state', label: 'State', phone: 'state' },
					{ key: 'boot', label: 'Starts at boot', phone: 'row' },
					{ key: 'act', label: 'Actions', phone: 'action' }
				]}
				{rows}
				rowKey={(u) => u.name}
				rowLabel={(u) => u.name}
				empty={show === 'failed' && !query ? 'No service has failed.' : 'No service matches.'}
			>
				{#snippet phone(u)}
					{const w = $derived(stateWord(u))}
					<Line about="for {short(u)}" menu={menu(u)} facts={[u.description, `starts at boot: ${boot(u).toLowerCase()}`]}>
						{#snippet name()}{short(u)}{/snippet}
						{#snippet badge()}{#if w === 'Failed'}<Badge icon="error" word={w} tone="strong" />{:else if w === 'Stopped'}<Badge symbol="○" word={w} tone="dashed" />{:else if u.active === 'active'}<Badge icon="ok" word={w} />{:else}<Badge symbol="…" word={w} />{/if}{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(u, key)}
					{#if key === 'name'}
						<span class="unit"><b>{short(u)}</b><span class="small">{u.description}</span></span>
					{:else if key === 'state'}
						{const w = $derived(stateWord(u))}
						{#if w === 'Failed'}<Badge icon="error" word={w} tone="strong" />{:else if w === 'Stopped'}<Badge symbol="○" word={w} tone="dashed" />{:else if u.active === 'active'}<Badge icon="ok" word={w} />{:else}<Badge symbol="…" word={w} />{/if}
					{:else if key === 'boot'}{boot(u)}
					{:else}<MenuButton compact label="Actions for {short(u)}" items={menu(u)} />{/if}
				{/snippet}
			</ResponsiveTable>
			{#if more}<p class="note">There are more services than are listed here.</p>{/if}
		{:else if !error}<p class="note">Reading the services…</p>{/if}
	</Card>
</JobsGate>
<HostRun bind:this={run} />

<style>
	.tools {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	.unit {
		display: block;
		font-weight: 400;
	}
	.unit .small {
		display: block;
	}
</style>
