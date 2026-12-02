<script lang="ts">
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import { flash } from '../../lib/flow.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../lib/ResponsiveTable.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import { absolute } from '../../lib/time';
	import { ApiError, Cancelled, runAction } from '../../lib/api';
	import { domainPath, isPausedName, isSettingUp, listDomains, panelStatus, retryAvailable, splitHeading, stateMark, type Domain, type DomainList, type PanelStatus } from '../../lib/domains';
	import {
		DOCS_URL,
		SEC6_DOCS_URL,
		STATE_ORDER,
		attentionOf,
		deployPath,
		deployStatusInfo,
		getExposure,
		listServices,
		loadErrorMessage,
		servicePath,
		type Exposure,
		type Service
	} from '../../lib/services';

	// Shown once, right after signing in; never from storage.
	let notice = $state(flash.notice);
	let unrecorded = $state(flash.audit === 'unrecorded');
	flash.notice = undefined;
	flash.audit = undefined;
	// A dismissed banner takes its button with it, so focus moves to the heading.
	async function dismiss(hide: () => void) {
		hide();
		await tick();
		document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
	}
	const failures = $derived(notice?.totp_failures ?? 0);
	const when = $derived(notice?.last_failure_at ? new Date(notice.last_failure_at * 1000).toISOString().slice(0, 16).replace('T', ' ') + ' UTC' : '');

	// The summary loads on navigation and by Refresh only: no polling, no timers.
	let services: Service[] | undefined = $state();
	let exposure: Exposure | undefined = $state();
	let exposureFailed = $state(false);
	// Domains and the panel address: courtesies like the exposure check (the rest still shows without them). Loaded once, never polled.
	let dlist: DomainList | undefined = $state();
	let panel: PanelStatus | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let loadedAt = $state('');
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing the overview…' : '';
		try {
			// The exposure check is a courtesy: when Docker cannot answer, the rest still shows.
			const [list, exp, dl, pn] = await Promise.all([
				listServices(c.signal),
				getExposure(c.signal).then(
					(x) => ({ ok: true as const, x }),
					(e) => {
						if (e instanceof DOMException && e.name === 'AbortError') throw e;
						return { ok: false as const, x: undefined };
					}
				),
				listDomains(undefined, c.signal).catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				}),
				panelStatus(c.signal).catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				})
			]);
			if (c !== ctrl) return;
			dlist = dl;
			panel = pn;
			services = list;
			exposure = exp.x;
			exposureFailed = !exp.ok;
			loadedAt = new Date().toISOString();
			if (announce) {
				const needing = list.filter((s) => attentionOf(s).length > 0).length;
				status =
					`Updated. ${list.length} ${list.length === 1 ? 'service' : 'services'}, ${needing} ${needing === 1 ? 'needs' : 'need'} attention.` +
					(exp.ok ? '' : ' Could not check which other containers publish ports.');
				clearLater();
			} else status = '';
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			services = undefined;
			exposure = undefined;
			status = '';
			error = msg;
			await tick();
			alerts?.focus();
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	// "Updated." is cleared a few seconds after a Refresh (one timeout started by the
	// click; nothing runs while the page is idle).
	let clearTimer: ReturnType<typeof setTimeout> | undefined;
	function clearLater() {
		clearTimeout(clearTimer);
		clearTimer = setTimeout(() => (status = ''), 8000);
	}
	onMount(() => void load(false));
	onDestroy(() => {
		ctrl?.abort();
		clearTimeout(clearTimer);
	});

	const counts = $derived.by(() => {
		const n: Record<string, number> = {};
		for (const s of services ?? []) n[s.state] = (n[s.state] ?? 0) + 1;
		return n;
	});
	const attention = $derived((services ?? []).map((s) => ({ s, items: attentionOf(s) })).filter((x) => x.items.length > 0));
	const recent = $derived(
		(services ?? [])
			.filter((s) => s.last_deploy)
			.sort((a, b) => (b.last_deploy!.created_at < a.last_deploy!.created_at ? -1 : b.last_deploy!.created_at > a.last_deploy!.created_at ? 1 : 0))
			.slice(0, 5)
	);
	type Entry = { key: string; symbol: string; text: string; domain?: Domain; href?: string; hrefText?: string; replace?: boolean };
	const rank = (d: Domain) => (d.state === 'expired' ? 0 : d.code === 'byo_expiring' && d.state === 'needs_action' ? 1 : d.state === 'needs_action' ? 2 : d.state === 'paused' ? 3 : 4);
	const domainEntries = $derived.by<Entry[]>(() => {
		const out: { r: number; days: number; e: Entry }[] = [];
		for (const d of dlist?.domains ?? []) {
			const worry = d.state === 'needs_action' || d.state === 'paused' || d.state === 'expired' || (d.state === 'secure' && d.code === 'byo_expiring');
			if (!worry || !d.message) continue;
			const m = splitHeading(d.message.heading);
			const sym = d.state === 'secure' ? '◇' : stateMark(d).symbol === '…' ? m.symbol : m.symbol;
			out.push({ r: rank(d), days: d.days_left ?? 999, e: { key: d.name, symbol: sym, domain: d, text: `${d.name}: ${m.word}. ${d.message.happened.trim()}`, replace: d.source === 'upload' } });
		}
		return out.sort((a, b) => a.r - b.r || a.days - b.days).map((x) => x.e);
	});
	const settingUpList = $derived((dlist?.domains ?? []).filter(isSettingUp));
	const proxyProblem = $derived(dlist?.config_error || dlist?.boot_error || '');
	const panelEntries = $derived.by<Entry[]>(() => {
		const out: Entry[] = [];
		const p = panel;
		if (!p) return out;
		if (p.domain && !p.trusted && (p.state === 'needs_action' || p.state === 'paused') && p.message) {
			const m = splitHeading(p.message.heading);
			out.push({ key: 'panel', symbol: m.symbol, text: `${p.domain} (the panel's own certificate): ${m.word}. ${p.message.happened.trim()} The IP address keeps working.`, href: '/settings/panel', hrefText: 'Open Panel address' });
		}
		if (p.checklist?.pending) out.push({ key: 'checklist', symbol: '◆', text: `Your sign-in: Your sign-in was set up over a self-signed connection, which someone on the network could have watched. Set it up again at https://${p.checklist.domain}.`, href: '/settings/security', hrefText: 'Open the checklist' });
		if (p.domain && p.trusted && p.keep_ip) out.push({ key: 'keepip', symbol: '◇', text: 'Panel on the IP address: The IP address still opens the panel, because "Keep the panel working on the IP address" is on. Turn it off to send it to the domain.', href: '/settings/panel', hrefText: 'Open Panel address' });
		return out;
	});
	const anyExtra = $derived(domainEntries.length > 0 || !!proxyProblem || panelEntries.length > 0);

	async function retryNow(d: Domain) {
		try {
			const out = await runAction<{ applied: boolean; notice?: string }>('domains.retry', { name: d.name });
			dlist = await listDomains();
			status = '';
			await tick();
			status = out.applied ? `Trying again for ${d.name}.` : (out.notice ?? `Saved, but not applied yet for ${d.name}.`);
		} catch (e) {
			if (e instanceof Cancelled) return;
			status = '';
			error = e instanceof ApiError ? e.message : 'Could not try again.';
			await tick();
			alerts?.focus();
		}
	}

	const shownContainers = $derived((exposure?.containers ?? []).slice(0, 10));
	const exposed = $derived(exposure?.containers.length ?? 0);
	// The port a container publishes on this server is its host port. The same port on
	// 0.0.0.0 and on :: is one entry.
	const portText = (c: { ports: { host_port: number; proto: string }[]; ports_truncated?: boolean }) =>
		[...new Set(c.ports.map((p) => `${p.host_port}/${p.proto}`))].join(', ') + (c.ports_truncated ? ', …' : '');
	const whenText = (l: { status: string; created_at: string; finished_at?: string }) =>
		l.finished_at ? `finished ${absolute(l.finished_at)}` : `${l.status === 'queued' ? 'queued' : 'started'} ${absolute(l.created_at)}`;
	const recentColumns = [
		{ key: 'deploy', label: 'Deploy' },
		{ key: 'result', label: 'Result' },
		{ key: 'image', label: 'Image' },
		{ key: 'when', label: 'When' }
	];
</script>

<svelte:head>
	<title>Overview · ServerDock</title>
</svelte:head>

<PageHeading>Overview</PageHeading>

{#if unrecorded}
	<div role="alert" class="banner">
		<p><span aria-hidden="true">▲</span> The audit record for this action could not be written. It went through, but check the server's disk and logs.</p>
		<button type="button" onclick={() => dismiss(() => (unrecorded = false))}>Dismiss audit warning</button>
	</div>
{/if}
{#if failures > 0}
	<div role="status" class="banner">
		<p>
			{failures} wrong two-factor {failures === 1 ? 'code was' : 'codes were'} entered since your last sign-in{when ? `, the latest at ${when}` : ''}{notice?.last_failure_ip ? ` from ${notice.last_failure_ip}` : ''}.
			If that was not you, change your password.
		</p>
		<button type="button" onclick={() => dismiss(() => (notice = undefined))}>Dismiss sign-in notice</button>
	</div>
{/if}

<div class="toolbar">
	<a class="primary" href="/services/new">New service</a>
	<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
	{#if loadedAt}<span class="note tight">{error ? 'Last loaded' : 'Loaded'} {absolute(loadedAt)}</span>{/if}
</div>

<Alerts {error} {status} bind:this={alerts} />

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the overview. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the overview…</p>
{:else}
	{#if exposed > 0}
		<section class="banner exposure" aria-labelledby="exposure-title" data-testid="exposure-banner">
			<h2 id="exposure-title"><span aria-hidden="true">▲</span> Other containers use this server's address</h2>
			<p>
				{exposed}
				{exposed === 1 ? 'container publishes a port' : 'containers publish ports'} on this server's address:
				{#each shownContainers as c, i (c.name)}{i > 0 ? ', ' : ''}{c.name} ({portText(c)}){/each}{#if exposed > shownContainers.length || exposure?.truncated}, and more{/if}.
				A service there that uses HTTPS could receive your panel sign-in cookie.
				<a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a>
			</p>
		</section>
	{:else if exposureFailed}
		<p class="note"><span aria-hidden="true">◌</span> Could not check which other containers publish ports on this server.</p>
	{/if}

	{#snippet extras()}
		{#if domainEntries.length}
			<h3>Domains</h3>
			<ul class="attention" data-testid="domain-attention">
				{#each domainEntries as e (e.key)}
					{@const d = e.domain!}
					<li>
						<span aria-hidden="true">{e.symbol}</span> {e.text}
						<a href={domainPath(d.service, d.name)}>Open details<span class="sr"> for {d.name}</span></a>
						{#if e.replace && (d.state === 'expired' || d.code === 'byo_expiring' || d.code === 'cert_key_lost')} · <a href="{domainPath(d.service, d.name)}/certificate">Replace certificate<span class="sr"> for {d.name}</span></a>{/if}
						{#if isPausedName(d) && retryAvailable(d)} <button type="button" onclick={() => retryNow(d)}>Try again now<span class="sr"> for {d.name}</span></button>{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if proxyProblem}
			<h3>Proxy</h3>
			<ul class="attention" data-testid="proxy-attention"><li><span aria-hidden="true">▲</span> Proxy configuration: The proxy couldn't apply the latest configuration: {proxyProblem}. Apps keep serving with the previous configuration; new domains and changes wait. <a href={dlist?.domains[0] ? `/services/${dlist.domains[0].service}/domains` : '/services'}>Open Domains<span class="sr"> (choose a service)</span></a></li></ul>
		{/if}
		{#if panelEntries.length}
			<h3>Panel address</h3>
			<ul class="attention" data-testid="panel-attention">
				{#each panelEntries as e (e.key)}<li><span aria-hidden="true">{e.symbol}</span> {e.text} <a href={e.href}>{e.hrefText}</a></li>{/each}
			</ul>
		{/if}
	{/snippet}

	{#if services.length === 0}
		{#if anyExtra}<section aria-labelledby="attention-title" class="block"><h2 id="attention-title">Needs attention</h2>{@render extras()}</section>{/if}
		<section class="empty" aria-labelledby="empty-title">
			<h2 id="empty-title">No services yet</h2>
			<p>Deploy an image and ServerDock runs it, checks it is healthy and updates it without taking it offline.</p>
			<p><a class="primary" href="/services/new">Deploy an image</a></p>
			<p><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the documentation (opens GitHub)</a></p>
		</section>
	{:else}
		<section aria-labelledby="counts-title" class="block">
			<h2 id="counts-title">Services ({services.length})</h2>
			<ul class="counts" data-testid="state-counts">
				{#each STATE_ORDER as st (st)}
					<li data-state={st}><StateBadge state={st} />: <strong>{counts[st] ?? 0}</strong></li>
				{/each}
			</ul>
			<p><a class="button" href="/services">All services</a></p>
		</section>

		<section aria-labelledby="attention-title" class="block">
			<h2 id="attention-title">Needs attention</h2>
			{#if attention.length === 0 && !anyExtra}
				<p class="note">Nothing needs attention.</p>
			{/if}
			{#if attention.length > 0}
				<ul class="attention" data-testid="needs-attention">
					{#each attention as { s, items } (s.service)}
						<li>
							<a href={servicePath(s)}>{s.service}</a>
							<ul>
								{#each items as it (it.text)}<li><span aria-hidden="true">{it.symbol}</span> {it.text}</li>{/each}
							</ul>
						</li>
					{/each}
				</ul>
			{/if}
			{@render extras()}
		</section>
		{#if settingUpList.length}
			<section aria-labelledby="setup-title" class="block" data-testid="setting-up">
				<h2 id="setup-title">Domains setting up</h2>
				<ul class="attention">
					{#each settingUpList as d (d.name)}<li>{d.service}: <span aria-hidden="true">…</span> {d.name} is setting up HTTPS. <a href="/services/{d.service}/domains">Open Domains<span class="sr"> for {d.service}</span></a></li>{/each}
				</ul>
			</section>
		{/if}

		<section aria-labelledby="recent-title" class="block">
			<h2 id="recent-title">Recent deploys</h2>
			<ResponsiveTable
				caption="The latest deploy of the five most recently deployed services"
				columns={recentColumns}
				rows={recent}
				rowKey={(r: Service) => r.service}
				rowLabel={(r: Service) => r.service}
				empty="Nothing has been deployed yet."
			>
				{#snippet cell(r: Service, key: string)}
					{@const l = r.last_deploy!}
					{#if key === 'deploy'}
						<a href={deployPath(r.project, r.name, l.number)}>{r.service} #{l.number}</a>
					{:else if key === 'result'}
						{@const st = deployStatusInfo(l.status)}
						<span class="nowrap"><span aria-hidden="true">{st.symbol}</span> {st.word}</span>
					{:else if key === 'image'}
						<code>{l.image_ref ?? ''}</code>
					{:else if key === 'when'}
						{whenText(l)}
					{/if}
				{/snippet}
			</ResponsiveTable>
		</section>
	{/if}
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
	.block {
		margin: 0 0 1.5rem;
		max-width: 56rem;
	}
	.counts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 1.5rem;
		list-style: none;
		margin: 0 0 0.75rem;
		padding: 0;
	}
	.attention,
	.attention ul {
		margin: 0;
		padding-left: 1.25rem;
	}
	.attention > li {
		margin: 0 0 0.75rem;
	}
	.exposure h2 {
		margin: 0 0 0.5rem;
	}
	.exposure p {
		margin: 0;
	}
	.attention a,
	.exposure a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.exposure p a {
		display: inline;
		padding: 0.75rem 0;
	}
	.tight {
		margin: 0;
	}
	.nowrap {
		white-space: nowrap;
	}
</style>
