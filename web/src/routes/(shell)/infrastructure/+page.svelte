<script lang="ts">
	import Line from '../../../lib/Line.svelte';
	import MoreMenu from '../../../lib/MoreMenu.svelte';
	import Icon from '../../../lib/Icon.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	// Monitoring, the first page of Infrastructure: this server's CPU, memory and disk, what runs on it, its busiest services
	// and what happened last. Read on load and by Refresh; no polling. A member sees the CPU, the memory and the services.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import ServerSwitcher from '../../../lib/ServerSwitcher.svelte';
	import { screen } from '../../../lib/screen.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import Ring from '../../../lib/Ring.svelte';
	import Donut from '../../../lib/Donut.svelte';
	import StateBadge from '../../../lib/StateBadge.svelte';
	import { runAction } from '../../../lib/api';
	import { listDatabases, type Database } from '../../../lib/databases';
	import { listDomains, panelStatus, type DomainList, type PanelStatus } from '../../../lib/domains';
	import { collapseRuns } from '../../../lib/labels';
	import { can, isAdmin } from '../../../lib/me.svelte';
	import { activityLine, clockText, factsOf, getActivity, getHost, getTop, ringsOf, subtitleOf, topRows, type ActivityItem, type SystemHost, type Top, type TopRow } from '../../../lib/overview';
	import { getDocker, listServices, loadErrorMessage, servicePath, type DockerInfo, type Service } from '../../../lib/services';

	const admin = isAdmin();
	let services: Service[] | undefined = $state();
	let databases: Database[] | undefined = $state();
	let docker: DockerInfo | undefined = $state();
	let panel: PanelStatus | undefined = $state();
	let panelCertEnd: string | undefined = $state();
	let host: SystemHost | undefined = $state();
	let dlist: DomainList | undefined = $state();
	let top: Top | undefined = $state();
	let topFailed = $state(false);
	let activity: ActivityItem[] | undefined = $state();
	let activityFailed = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let loadedAt = $state('');
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;
	let clearTimer: ReturnType<typeof setTimeout> | undefined;

	/** A courtesy call: its failure is a value, never an exception (an abort still is one). */
	const soft = <T,>(p: Promise<T>) =>
		p.then(
			(x) => ({ ok: true as const, x }),
			(e) => {
				if (e instanceof DOMException && e.name === 'AbortError') throw e;
				return { ok: false as const, x: undefined };
			}
		);
	// What the person may not read is not asked for, and is not said to be unread.
	const ask = <T,>(action: string, fn: () => Promise<T>) => (can(action) ? soft(fn()) : Promise.resolve({ ok: true as const, x: undefined }));

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing…' : '';
		try {
			const [list, dock, pn, hst, act, dbs, tp, dl] = await Promise.all([
				listServices(c.signal),
				ask('system.docker', () => getDocker(c.signal)),
				ask('panel.status', () => panelStatus(c.signal)),
				ask('system.host', () => getHost(c.signal)),
				ask('activity.recent', () => getActivity(c.signal)),
				ask('databases.list', () => listDatabases(c.signal)),
				ask('metrics.top', () => getTop(c.signal)),
				soft(listDomains(undefined, c.signal))
			]);
			// The panel's own certificate date is read only when there is no panel domain (a domain's date is in panel.status).
			const cert = pn.x && !pn.x.domain ? await soft(runAction<{ not_after?: string }>('system.panel_cert', {}, c.signal)) : undefined;
			if (c !== ctrl) return;
			services = list;
			docker = dock.x;
			panel = pn.x;
			panelCertEnd = cert?.x?.not_after;
			host = hst.x;
			activity = act.x;
			activityFailed = !act.ok;
			databases = dbs.x;
			top = tp.x;
			topFailed = !tp.ok;
			dlist = dl.x;
			loadedAt = new Date().toISOString();
			status = announce ? `Updated.${hst.ok && dock.ok && act.ok && dbs.ok && tp.ok && pn.ok ? '' : ' Some details could not be read.'}` : '';
			if (announce) clearTimer = setTimeout(() => (status = ''), 8000);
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
	onDestroy(() => {
		ctrl?.abort();
		clearTimeout(clearTimer);
	});

	const rings = $derived(ringsOf(host).filter((r) => admin || r.key === 'cpu' || r.key === 'memory'));
	const now = $derived(new Date(host?.sampled_at ?? (loadedAt || Date.now())));
	const facts = $derived(factsOf({ services, databases, docker, panel, panelCertEnd, host, now }).filter((f) => admin || f.key === 'services' || f.key === 'databases'));
	const sub = $derived(subtitleOf(host));
	const busiest = $derived(topRows(top, services ?? []));
	const topColumns = [
		{ key: 'service', label: 'Service' },
		{ key: 'status', label: 'Status', phone: 'state' },
		{ key: 'cpu', label: 'CPU', phone: 'inline' },
		{ key: 'mem', label: 'Memory', phone: 'inline' }
	];
	const lines = $derived(collapseRuns(activity ?? []).map((it, i) => ({ ...activityLine(it, i, dlist?.domains), n: it.n, from: it.from })));
</script>

<svelte:head>
	<title>Monitoring · Infrastructure · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>This server</PageHeading>
		{#if loadedAt}
			<p class="sub">{#if sub.at && !error}{sub.lead}{sub.lead ? ' · ' : ''}updated <time datetime={sub.at.iso}>{sub.at.text}</time>{:else}{error ? 'Last loaded' : 'Loaded'} <time datetime={loadedAt}>{clockText(loadedAt)}</time>{/if}</p>
		{/if}
	</div>
	<div class="actions">
		{#if admin && screen.wide}<a class="button" href="/servers/local"><Icon name="servers" />Server details</a>{/if}
		<RefreshButton onclick={() => !loading && load(true)} busy={loading} />
		{#if admin && !screen.wide}<MoreMenu label="More for this server" items={[{ label: 'Server details', icon: 'servers', href: '/servers/local' }]} />{/if}
	</div>
</div>

{#if !screen.wide}<ServerSwitcher />{/if}

<Alerts {error} {status} bind:this={alerts} />

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load this page. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Reading the server…</p>
{:else}
	<section class="strip" aria-labelledby="usage-title">
		<h2 id="usage-title" class="sr">Server usage</h2>
		{#each rings as r (r.key)}<Ring ring={r} />{/each}
	</section>

	<dl class="strip">
		{#each facts as f (f.key)}
			<div data-fact={f.key}>
				<dt>{f.label}</dt>
				<dd>
					{#if f.href}<a class="fig" href={f.href}>{f.text}</a>{:else}<span class="fig">{f.text}</span>{/if}
					{#if f.sub.length}<span class="small">{#each f.sub as p, i (i)}{#if typeof p === 'string'}{p}{:else}<time datetime={p.iso}>{p.text}</time>{/if}{/each}</span>{/if}
				</dd>
			</div>
		{/each}
	</dl>

	<div class="row wide">
		<Card id="busiest" title="Busiest services" testid="busiest-card">
			{#if topFailed || !top}
				<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the busiest services. Use Refresh to try again.</p>
			{:else if !top.collected}
				<p class="note">Not collected on this server.</p>
			{:else if busiest.length === 0}
				<p class="note">No samples yet: nothing ran in the last minute.</p>
			{:else}
				<ResponsiveTable caption="Busiest services" hideCaption columns={topColumns} rows={busiest} rowKey={(r: TopRow) => r.service} rowLabel={(r: TopRow) => r.service} empty="">
					{#snippet phone(r: TopRow)}
						<Line>
							{#snippet name()}<a href={servicePath(r)}>{r.service}</a>{/snippet}
							{#snippet badge()}{#if r.state}<StateBadge state={r.state} instances={r.instances} />{:else}<span aria-hidden="true">◌</span>{' '}Unknown{/if}{/snippet}
							{#snippet more()}CPU {r.cpu === '◌' ? 'unknown' : `${r.cpu} of one core`} · memory {r.mem === '◌' ? 'unknown' : r.mem}{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(r: TopRow, key: string)}
						{#if key === 'service'}
							<a href={servicePath(r)}>{r.service}</a>
						{:else if key === 'status'}
							{#if r.state}<StateBadge state={r.state} instances={r.instances} />{:else}<span aria-hidden="true">◌</span>{' '}Unknown{/if}
						{:else if key === 'cpu'}
							{#if r.cpu === '◌'}<span aria-hidden="true">◌</span><span class="sr">Unknown</span>{:else}<span class="use"><Donut pct={r.cpuPct} />{r.cpu}<span class="sr"> of one core</span></span>{/if}
						{:else if r.mem === '◌'}<span aria-hidden="true">◌</span><span class="sr">Unknown</span>{:else}<span class="use">{#if r.memPct !== undefined}<Donut pct={r.memPct} />{/if}{r.mem}</span>{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}
			<p class="acts more"><a href="/services">All {services.length} {services.length === 1 ? 'service' : 'services'}</a></p>
		</Card>

		{#if admin}
			<Card id="activity" title="Recent activity" testid="activity-card">
				{#if activityFailed}
					<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the recent activity. Use Refresh to try again.</p>
				{:else if lines.length === 0}
					<p class="note">Nothing has happened yet.</p>
				{:else}
					<ul class="rows act" role="list">
						{#each lines as l (l.key)}
							<li>
								<span>
									{#if l.subject}<strong>{#if l.subjectHref}<a href={l.subjectHref}>{l.subject}</a>{:else}{l.subject}{/if}</strong>{' · '}{/if}{#if l.deployHref}<a href={l.deployHref}>{l.label}{#if l.subject}<span class="sr"> for {l.subject}</span>{/if}</a>{:else}{l.label}{#if l.n > 1}{' '}<span aria-hidden="true">× {l.n}</span><span class="sr">, {l.n} times</span>{/if}{/if}
								</span>
								<time class="small" datetime={l.at}>{#if l.n > 1}{clockText(l.from).replace(/ UTC$/, '')}–{/if}{clockText(l.at)}</time>
								{#if l.detail}<small class="small">{l.detail}</small>{/if}
							</li>
						{/each}
					</ul>
				{/if}
			</Card>
		{/if}
	</div>
{/if}

<style>
	.more {
		margin: 0.5rem 0 0;
	}
	/* The usage bars are cells of one strip here, not cards. */
	.strip :global(.ring) {
		border: 0;
		border-radius: 0;
	}
</style>
