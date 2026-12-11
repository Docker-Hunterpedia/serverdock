<script lang="ts">
	import { afterNavigate } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import DomainState from '../../../lib/DomainState.svelte';
	import { splitHeading } from '../../../lib/domains';
	import StateBadge from '../../../lib/StateBadge.svelte';
	import { takeListNotice } from '../../../lib/flow.svelte';
	import { absolute } from '../../../lib/time';
	import { runAction } from '../../../lib/api';
	import { DOCS_URL, imageParts, appAddress, deployStatusInfo, listServices, loadErrorMessage, memoryText, oomWhen, servicePath, type DeleteResult, type Service } from '../../../lib/services';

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

	/** A digest's hex in a table cell: its first 12 characters (the cell's title has the whole reference). */
	const shortPart = (p: string) => (/^[0-9a-f]{32,}$/.test(p) ? p.slice(0, 12) + '…' : p);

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

<div class="head">
	<div>
		<PageHeading>Services</PageHeading>
		{#if services && !error}<p class="sub">{services.length} {services.length === 1 ? 'service' : 'services'} in {groups.length} {groups.length === 1 ? 'project' : 'projects'} · times are UTC</p>{/if}
	</div>
	<div class="actions">
		<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
		<a class="button" href="/compose">Compose stack</a>
		<a class="primary" href="/services/new">New service</a>
	</div>
</div>

<Alerts {error} {status} bind:this={alerts} />

{#if deleteState === 'done'}
	<div class="stack">
		<Card id="delete-result" title="Result of the delete" testid="delete-result">
			<div class="cardtext">
				<p>{deleteLead}</p>
				{#if deleteLines.length}
					<p>Volumes:</p>
					<ul>
						{#each deleteLines as l, i (i)}<li>{l}</li>{/each}
					</ul>
					{#if deleteLines.some((l) => /kept/i.test(l))}<p class="hint">A kept volume stays on this server with its data until you remove it yourself with Docker.</p>{/if}
				{/if}
			</div>
		</Card>
	</div>
{/if}

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the services. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the services…</p>
{:else if services.length === 0}
	<Card id="empty" title="No services yet">
		<div class="cardtext">
			<p>A service is one app that ServerDock runs from a Docker image, keeps healthy and updates without taking it offline.</p>
			<p><a class="primary" href="/services/new">Deploy an image</a></p>
			<p><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the first-deploy guide (opens GitHub)</a></p>
		</div>
	</Card>
{:else}
	{#each groups as [project, rows] (project)}
		<div class="stack">
			<Card id="project-{project}" srTitle="Project" title={project} landmark={false}>
			<div class="svc">
			<ResponsiveTable
				hideCaption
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
							<span class="tnw">No domain</span>
						{:else}
							{@const p = ds.find((x) => x.primary) ?? ds[0]}
							<code>{p.unicode || p.name}</code> <DomainState domain={p} />{#if ds.length > 1}{' '}<span class="more">and {ds.length - 1} more</span>{/if}
							{#if p.state === 'needs_action' && p.message}<span class="more">: {splitHeading(p.message.heading).word}</span>{/if}
						{/if}
					{:else if key === 'image'}
						<code class="img" title={r.image_ref}><span aria-hidden="true">{#each imageParts(r.image_ref) as part, i (i)}{shortPart(part)}<wbr />{/each}</span><span class="sr">{r.image_ref}</span></code>
					{:else if key === 'memory'}
						{memoryText(r.memory_mb)}
						{#if r.last_oom_at}<span class="small warn"><span aria-hidden="true">▲</span> ran out of memory {oomWhen(r)}</span>{/if}
					{:else if key === 'live'}
						{r.active_deploy ? `#${r.active_deploy}` : 'None yet'}
					{:else if key === 'address'}
						{#if r.public_port}<code class="tnw">{appAddress(r.public_port)}</code>{:else}Not exposed{/if}
					{:else if key === 'last'}
						{#if r.last_deploy}
							{@const st = deployStatusInfo(r.last_deploy.status)}
							#{r.last_deploy.number} <span class="nw"><span aria-hidden="true">{st.symbol}</span> {st.word}</span>
							<span class="small">{r.last_deploy.finished_at ? `Finished ${absolute(r.last_deploy.finished_at)}` : `${r.last_deploy.status === 'queued' ? 'Queued' : 'Started'} ${absolute(r.last_deploy.created_at)}`}</span>
						{:else}
							Never deployed
						{/if}
					{/if}
				{/snippet}
			</ResponsiveTable>
			</div>
			</Card>
		</div>
	{/each}
{/if}

<style>
	/* Headers and short values stay on one line; an image reference wraps only after a "/" or before its tag, a
	   digest shows its first 12 characters (the full reference is the title), and anything still too long for the
	   column ends in an ellipsis. Where the
	   table still does not fit, it scrolls inside its own box. */
	.svc :global(thead th),
	.svc :global(td .tnw) {
		white-space: nowrap;
	}
	.img {
		display: inline-block;
		max-width: 16rem;
		overflow: hidden;
		text-overflow: ellipsis;
		vertical-align: top;
		font-size: 0.8125rem;
	}
</style>
