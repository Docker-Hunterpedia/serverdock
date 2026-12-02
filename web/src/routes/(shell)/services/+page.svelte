<script lang="ts">
	import { afterNavigate } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import DomainState from '../../../lib/DomainState.svelte';
	import { splitHeading } from '../../../lib/domains';
	import StateBadge from '../../../lib/StateBadge.svelte';
	import { takeListNotice } from '../../../lib/flow.svelte';
	import { absolute } from '../../../lib/time';
	import { runAction } from '../../../lib/api';
	import { DOCS_URL, appAddress, deployStatusInfo, listServices, loadErrorMessage, memoryText, oomWhen, servicePath, type DeleteResult, type Service } from '../../../lib/services';

	// Loaded on navigation and by Refresh; nothing else: no polling and no timers.
	let services: Service[] | undefined = $state();
	let error: string | null = $state(null);
	// A message left by the page that sent us here (a queued delete): shown once, in the status region.
	const { message: notice, job: deleteJob, ref: deletedRef } = takeListNotice();
	// What a queued delete did, read from services.delete_result (the service's own rows are gone by then). Asked on load and on Refresh only.
	let deleteState: 'unknown' | 'pending' | 'done' = $state(deleteJob ? 'pending' : 'unknown');
	let deleteLines: string[] = $state([]);
	let deleteLead = $state('');
	async function checkDelete(signal: AbortSignal) {
		if (!deleteJob || deleteState === 'done') return;
		try {
			const r = await runAction<DeleteResult>('services.delete_result', { job: deleteJob }, signal);
			if (r.state === 'succeeded') {
				deleteLead = `Deleted ${deletedRef ?? r.service}.`;
				deleteLines = r.volumes ?? [];
				deleteState = 'done';
				// Said in the status region (and the result stays on the page below it).
				status = `${deleteLead}${deleteLines.length ? ` Volumes: ${deleteLines.join(' ')}` : ''}`;
			} else if (r.state === 'failed' || r.state === 'cancelled') {
				deleteLead = r.state === 'failed' ? `The delete of ${deletedRef ?? r.service} failed. The service may still be listed: open it and use Delete again.` : `The delete of ${deletedRef ?? r.service} was cancelled. Nothing was deleted.`;
				deleteLines = r.volumes ?? [];
				deleteState = 'done';
				status = `${deleteLead}${deleteLines.length ? ` Volumes: ${deleteLines.join(' ')}` : ''}`;
			}
		} catch {
			/* the result is a courtesy: the queued notice stays */
		}
	}
	let status = $state('');
	let loading = $state(true);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing the list…' : status;
		try {
			const list = await listServices(c.signal);
			if (c !== ctrl) return;
			services = list;
			await checkDelete(c.signal);
			status = announce && deleteState !== 'done' ? `Updated. ${list.length} ${list.length === 1 ? 'service' : 'services'}.` : status;
			if (announce) clearLater();
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			// A12: the stale list is replaced by an honest "unknown" line.
			services = undefined;
			status = '';
			error = msg;
			await tick();
			alerts?.focus();
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	// One timeout, started by the Refresh click, clears "Updated."; nothing runs while idle.
	let clearTimer: ReturnType<typeof setTimeout> | undefined;
	function clearLater() {
		clearTimeout(clearTimer);
		clearTimer = setTimeout(() => (status = ''), 8000);
	}
	onMount(async () => {
		void load(false);
		// Set after the region exists, so a screen reader announces it.
		if (notice) {
			await tick();
			status = notice;
		}
	});
	// After a queued delete the control that was used is gone: focus goes to the page status, which says what was queued.
	afterNavigate(async (nav) => {
		if (nav.type === 'enter' || !notice) return;
		await tick();
		await tick();
		alerts?.focusStatus();
	});
	onDestroy(() => {
		ctrl?.abort();
		clearTimeout(clearTimer);
	});

	const groups = $derived.by(() => {
		const by = new Map<string, Service[]>();
		for (const s of services ?? []) by.set(s.project, [...(by.get(s.project) ?? []), s]);
		return [...by.entries()];
	});

	const columns = [
		{ key: 'name', label: 'Name' },
		{ key: 'state', label: 'State' },
		{ key: 'domain', label: 'Domain' },
		{ key: 'image', label: 'Image' },
		{ key: 'memory', label: 'Memory' },
		{ key: 'live', label: 'Live deploy' },
		{ key: 'address', label: 'Address' },
		{ key: 'last', label: 'Last deploy' }
	];
</script>

<svelte:head>
	<title>Services · ServerDock</title>
</svelte:head>

<PageHeading>Services</PageHeading>

<div class="toolbar">
	<a class="primary" href="/services/new">New service</a>
	<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
</div>

<Alerts {error} {status} bind:this={alerts} />

{#if deleteState === 'done'}
	<section class="delete-result" aria-labelledby="delete-result-h" data-testid="delete-result">
		<h2 id="delete-result-h" class="sr">Result of the delete</h2>
		<p>{deleteLead}</p>
		{#if deleteLines.length}
			<p>Volumes:</p>
			<ul>
				{#each deleteLines as l, i (i)}<li>{l}</li>{/each}
			</ul>
			{#if deleteLines.some((l) => /kept/i.test(l))}<p class="hint">A kept volume stays on this server with its data until you remove it yourself with Docker.</p>{/if}
		{/if}
	</section>
{/if}

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the services. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the services…</p>
{:else if services.length === 0}
	<section class="empty" aria-labelledby="empty-title">
		<h2 id="empty-title">No services yet</h2>
		<p>A service is one app that ServerDock runs from a Docker image, keeps healthy and updates without taking it offline.</p>
		<p><a class="primary" href="/services/new">Deploy an image</a></p>
		<p><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the documentation (opens GitHub)</a></p>
	</section>
{:else}
	{#each groups as [project, rows] (project)}
		<section class="group">
			<h2><span class="sr">Project</span> {project}</h2>
			<ResponsiveTable
				caption="Services in {project}"
				{columns}
				{rows}
				rowKey={(r: Service) => r.service}
				rowLabel={(r: Service) => r.service}
				empty="No services."
			>
				{#snippet cell(r: Service, key: string)}
					{#if key === 'name'}
						<a href={servicePath(r)} class:long-name={r.name.length > 16}>{r.name}</a>
					{:else if key === 'state'}
						<StateBadge state={r.state} />
					{:else if key === 'domain'}
						{@const ds = r.domains ?? []}
						{#if ds.length === 0}
							No domain
						{:else}
							{@const p = ds.find((x) => x.primary) ?? ds[0]}
							<code>{p.unicode || p.name}</code> <DomainState domain={p} />{#if ds.length > 1}<span class="more"> and {ds.length - 1} more</span>{/if}
							{#if p.state === 'needs_action' && p.message}<span class="more">: {splitHeading(p.message.heading).word}</span>{/if}
						{/if}
					{:else if key === 'image'}
						<code>{r.image_ref}</code>
					{:else if key === 'memory'}
						{memoryText(r.memory_mb)}
						{#if r.last_oom_at}<span class="oom"><span aria-hidden="true">▲</span> ran out of memory {oomWhen(r)}</span>{/if}
					{:else if key === 'live'}
						{r.active_deploy ? `#${r.active_deploy}` : 'None yet'}
					{:else if key === 'address'}
						{#if r.public_port}<code>{appAddress(r.public_port)}</code>{:else}Not exposed{/if}
					{:else if key === 'last'}
						{#if r.last_deploy}
							{@const st = deployStatusInfo(r.last_deploy.status)}
							#{r.last_deploy.number} <span class="nowrap"><span aria-hidden="true">{st.symbol}</span> {st.word}</span>,
							{r.last_deploy.finished_at ? `finished ${absolute(r.last_deploy.finished_at)}` : `${r.last_deploy.status === 'queued' ? 'queued' : 'started'} ${absolute(r.last_deploy.created_at)}`}
						{:else}
							Never deployed
						{/if}
					{/if}
				{/snippet}
			</ResponsiveTable>
		</section>
	{/each}
{/if}

<style>
	.empty {
		border: 1px dashed var(--border);
		border-radius: 0.75rem;
		padding: 1.5rem;
		max-width: 40rem;
	}
	.empty p {
		margin: 0 0 0.75rem;
	}
	.group {
		margin: 0 0 1.5rem;
	}
	.nowrap {
		white-space: nowrap;
	}
	.oom {
		display: block;
		font-weight: 600;
	}
	.delete-result {
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		padding: 0.75rem 1rem;
		margin: 0 0 1rem;
		max-width: 40rem;
		background: var(--surface);
	}
	.delete-result p,
	.delete-result ul {
		margin: 0 0 0.5rem;
	}
</style>
