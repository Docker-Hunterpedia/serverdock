<script lang="ts">
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import Card from '../../lib/Card.svelte';
	import { flash } from '../../lib/flow.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../lib/ResponsiveTable.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import { ApiError, Cancelled, runAction, signedOutReason } from '../../lib/api';
	import { getMaintenance, type Maintenance } from '../../lib/maintenance';
	import { goto } from '$app/navigation';
	import { domainPath, isPausedName, listDomains, panelStatus, retryAvailable, isSettingUp, type DomainList, type PanelStatus } from '../../lib/domains';
	import {
		activityLine,
		attentionEntries,
		checkState,
		clockText,
		filterServices,
		getActivity,
		getHost,
		liveVersion,
		serverFacts,
		shownText,
		type ActivityItem,
		type SystemHost
	} from '../../lib/overview';
	import {
		DOCS_URL,
		SEC6_DOCS_URL,
		ackDocker,
		checkTopic,
		clockCheck,
		getDocker,
		getChecks,
		getExposure,
		listServices,
		loadErrorMessage,
		safeDocs,
		servicePath,
		withCommands,
		type DockerInfo,
		type Exposure,
		type SystemChecks,
		type Service
	} from '../../lib/services';
	import { DOCKER_N13_URL } from '../../lib/services';
	import { collapseRuns } from '../../lib/labels';
	import { absolute } from '../../lib/time';
	import { accessText, checkState as shieldState, getShield, safeDocs as shieldDocs, sourceText, withCommands as shieldCommands, type ShieldStatus } from '../../lib/shield';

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
	const when = $derived(notice?.last_failure_at ? absolute(notice.last_failure_at) : '');

	// The summary loads on navigation and by Refresh only: no polling, no timers (each action is called once per load).
	let services: Service[] | undefined = $state();
	let exposure: Exposure | undefined = $state();
	let exposureFailed = $state(false);
	// Everything but the service list is a courtesy: when one call fails, its card says so and the rest still shows.
	let dlist: DomainList | undefined = $state();
	let panel: PanelStatus | undefined = $state();
	let docker: DockerInfo | undefined = $state();
	let dockerFailed = $state(false);
	let checks: SystemChecks | undefined = $state();
	let checksFailed = $state(false);
	let host: SystemHost | undefined = $state();
	let hostFailed = $state(false);
	let activity: ActivityItem[] | undefined = $state();
	let maintenance: Maintenance | undefined = $state();
	let activityFailed = $state(false);
	let shield: ShieldStatus | undefined = $state();
	let shieldFailed = $state(false);
	let exposureOpen = $state(false);
	let ackBusy = $state(false);
	let ackError: string | null = $state(null);
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let loadedAt = $state('');
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	/** A courtesy call: its failure is a value, never an exception (an abort still is one). */
	const soft = <T,>(p: Promise<T>) =>
		p.then(
			(x) => ({ ok: true as const, x }),
			(e) => {
				if (e instanceof DOMException && e.name === 'AbortError') throw e;
				return { ok: false as const, x: undefined };
			}
		);

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		ackError = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing the overview…' : '';
		try {
			const [list, exp, dock, chk, dl, pn, hst, act, mnt, shd] = await Promise.all([
				listServices(c.signal),
				soft(getExposure(c.signal)),
				soft(getDocker(c.signal)),
				soft(getChecks(c.signal)),
				listDomains(undefined, c.signal).catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				}),
				panelStatus(c.signal).catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				}),
				soft(getHost(c.signal)),
				soft(getActivity(c.signal)),
				soft(getMaintenance(c.signal)),
				soft(getShield(c.signal))
			]);
			if (c !== ctrl) return;
			dlist = dl;
			panel = pn;
			services = list;
			exposure = exp.x;
			exposureFailed = !exp.ok;
			docker = dock.x;
			dockerFailed = !dock.ok;
			checks = chk.x;
			checksFailed = !chk.ok;
			host = hst.x;
			hostFailed = !hst.ok;
			activity = act.x;
			activityFailed = !act.ok;
			maintenance = mnt.x;
			shield = shd.x;
			shieldFailed = !shd.ok;
			shown = ''; // the filter's last announcement does not outlive the list it counted
			loadedAt = new Date().toISOString();
			if (announce) {
				const needing = attentionEntries({ services: list, docker: dock.x, checks: chk.x, exposed: exp.x?.containers.length, domains: dl, panel: pn, maintenance: mnt.x }).length;
				const n = list.length;
				status =
					`Updated. ${n} ${n === 1 ? 'service' : 'services'}, ${needing === 0 ? 'nothing needs attention' : `${needing} ${needing === 1 ? 'item needs' : 'items need'} attention`}.` +
					(exp.ok ? '' : ' Could not check which other containers publish ports.') +
					(chk.ok ? (clockCheck(chk.x) && clockCheck(chk.x)!.state !== 'ok' ? ` The clock status is ${checkState(clockCheck(chk.x)!.state).word.toLowerCase()}.` : '') : ' Could not read the server checks.') +
					(hst.ok && dock.ok && act.ok && shd.ok ? '' : ' Some details could not be read.');
				clearLater();
			} else status = '';
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			services = undefined;
			exposure = undefined;
			docker = undefined;
			checks = undefined;
			host = undefined;
			activity = undefined;
			shield = undefined;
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
		clearTimeout(filterTimer);
	});

	/** After an action took away the button that had focus, focus goes to the heading of the card it was in (false: no card now). */
	function focusAttention(): boolean {
		const h = document.getElementById('attention-title');
		if (!h) return false;
		h.tabIndex = -1;
		h.focus();
		return true;
	}
	/** Acknowledging records the version that is shown; the server refuses if the engine is another one by now. */
	async function acknowledge() {
		if (!docker?.engine || ackBusy) return;
		const v = docker.engine;
		ackBusy = true;
		ackError = null;
		try {
			await ackDocker(v);
			docker = { ...docker, changed: false, acknowledged: v };
			status = `Docker version ${v} acknowledged. The entry is gone.`;
			await tick();
			// With nothing else needing attention the whole card goes with the entry: the status is where the result was said.
			if (!focusAttention()) alerts?.focusStatus();
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) {
				await loadErrorMessage(e);
				return;
			}
			ackError = e.status === 409 ? 'The Docker engine is not the version that was shown: it changed again. Use Refresh, then acknowledge the new version.' : `Could not acknowledge the Docker version: ${e.message}`;
			await tick();
			alerts?.focus();
		} finally {
			ackBusy = false;
		}
	}

	const entries = $derived(attentionEntries({ services, docker, checks, exposed: exposure?.containers.length, domains: dlist, panel, maintenance }));
	const settingUpList = $derived((dlist?.domains ?? []).filter(isSettingUp));

	let retryBusy = $state(false);
	async function retryNow(d: { name: string }) {
		if (retryBusy) return;
		retryBusy = true;
		let out: { applied: boolean; notice?: string };
		try {
			out = await runAction<{ applied: boolean; notice?: string }>('domains.retry', { name: d.name });
		} catch (e) {
			retryBusy = false;
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			if (e instanceof Cancelled) return;
			status = '';
			error = e instanceof ApiError ? e.message : 'Could not try again.';
			await tick();
			alerts?.focus();
			return;
		}
		// The retry was applied; a failed refresh of the list is said separately.
		let said = out.applied ? `Trying again for ${d.name}.` : (out.notice ?? `Saved, but not applied yet for ${d.name}.`);
		try {
			dlist = await listDomains();
		} catch {
			said += ' The list could not be refreshed: use Refresh to see the new state.';
		}
		error = null;
		status = '';
		await tick();
		status = said;
		await tick();
		focusAttention(); // the button may be gone now: focus goes to the card's heading
		retryBusy = false;
	}

	// ---- the services table and its filter (D18) ----
	let q = $state('');
	let shown = $state(''); // the live region's text: empty until the filter is used, then set 500 ms after the last keystroke
	let filterTimer: ReturnType<typeof setTimeout> | undefined;
	const domainOf = (s: Service) => {
		if (!dlist) return '◌ unknown';
		const mine = dlist.domains.filter((d) => d.service === s.service);
		return (mine.find((d) => d.primary) ?? mine[0])?.name ?? '—';
	};
	const rows = $derived(filterServices(services ?? [], q, domainOf));
	function onFilter() {
		clearTimeout(filterTimer);
		filterTimer = setTimeout(() => (shown = shownText(rows.length, services?.length ?? 0)), 500);
	}
	const columns = [
		{ key: 'service', label: 'Service' },
		{ key: 'status', label: 'Status' },
		{ key: 'version', label: 'Live version' },
		{ key: 'domain', label: 'Domain' }
	];

	// ---- the cards' view models ----
	const facts = $derived(serverFacts(host, hostFailed, docker, services));
	const exposed = $derived(exposure?.containers.length ?? 0);
	const shownContainers = $derived((exposure?.containers ?? []).slice(0, 10));
	// The port a container publishes on this server is its host port. The same port on
	// 0.0.0.0 and on :: is one entry.
	const portText = (c: { ports: { host_port: number; proto: string }[]; ports_truncated?: boolean }) =>
		[...new Set(c.ports.map((p) => `${p.host_port}/${p.proto}`))].join(', ') + (c.ports_truncated ? ', …' : '');
	const lines = $derived(collapseRuns(activity ?? []).map((it, i) => ({ ...activityLine(it, i, dlist?.domains), n: it.n, from: it.from })));
	const checkRows = $derived(checks?.checks ?? []);
</script>

<svelte:head>
	<title>Overview · ServerDock</title>
</svelte:head>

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

<div class="head">
	<div>
		<PageHeading>Overview</PageHeading>
		{#if loadedAt}
			<p class="sub">{#if services && !error}{services.length} {services.length === 1 ? 'service' : 'services'}{' · '}{/if}{error ? 'Last loaded' : 'Loaded'} <time datetime={loadedAt}>{clockText(loadedAt)}</time></p>
		{/if}
	</div>
	<div class="actions">
		<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
		<a class="primary" href="/services/new">New service</a>
	</div>
</div>

<Alerts error={error ?? ackError} {status} bind:this={alerts} />

{#snippet cmdText(text: string)}{#each withCommands(text) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}{/snippet}

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the overview. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the overview…</p>
{:else}
	{#if entries.length > 0}
		<div class="stack">
			<Card id="attention" title="Needs attention" strong>
				<ul class="rows alist" role="list" data-testid="needs-attention">
					{#each entries as e (e.key)}
						<li data-kind={e.kind}>
							<span aria-hidden="true">{e.symbol}</span>
							<div>
								{#if e.kind === 'service' && e.service}
									<a href={servicePath(e.service)}>{e.service.service}</a>: {e.text}
								{:else if e.kind === 'check' && e.check}
									<strong>{e.text}</strong>
									{#if safeDocs(e.check.docs)}<div class="acts"><a href={safeDocs(e.check.docs)} target="_blank" rel="noopener noreferrer">Read about {checkTopic(e.check.id)} (opens GitHub)</a></div>{/if}
								{:else if e.kind === 'docker' && docker}
									{e.text}
									<div class="acts"><button type="button" onclick={acknowledge} aria-disabled={ackBusy ? 'true' : undefined}>Acknowledge Docker version change ({docker.engine})</button></div>
								{:else if e.kind === 'domain' && e.domain}
									{@const d = e.domain}
									{e.text}
									<div class="acts">
										<a href={domainPath(d.service, d.name)}>Open details<span class="sr"> for {d.name}</span></a>
										{#if e.replace && (d.state === 'expired' || d.code === 'byo_expiring' || d.code === 'cert_key_lost')}<a href="{domainPath(d.service, d.name)}/certificate">Replace certificate<span class="sr"> for {d.name}</span></a>{/if}
										{#if isPausedName(d) && retryAvailable(d)}<button type="button" onclick={() => retryNow(d)} aria-disabled={retryBusy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button>{/if}
									</div>
								{:else}
									{e.text}
									{#if e.href}<div class="acts"><a href={e.href} onclick={() => e.kind === 'exposure' && (exposureOpen = true)}>{e.hrefText}{#if e.kind === 'proxy'}<span class="sr"> (choose a service)</span>{/if}</a></div>{/if}
								{/if}
							</div>
						</li>
					{/each}
				</ul>
			</Card>
		</div>
	{/if}

	<div class="row">
		<Card id="server" title="This server" testid="server-card">
			{#if hostFailed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the host details. Use Refresh to try again.</p>{/if}
			<dl class="kv">
				{#each facts as f (f.key)}
					<dt>{f.label}</dt>
					<dd data-fact={f.key}>
						{#if f.unknown}<span aria-hidden="true">◌</span>{' '}{/if}{f.text}
						{#if f.why}<span class="small">{f.why}</span>{/if}
						{#if f.meter}<meter aria-hidden="true" min="0" max={f.meter.max} value={f.meter.value}></meter>{/if}
					</dd>
				{/each}
			</dl>
			{#if docker?.engine}
				{#if docker.binds_enabled && docker.bind_warnings?.length}
					<div class="unknown-note" data-testid="bind-warnings">
						<p><span aria-hidden="true">▲</span> Bind mounts are on, and ServerDock's start found something to fix about the bind roots:</p>
						<ul>{#each docker.bind_warnings as w, i (i)}<li>{w}</li>{/each}</ul>
					</div>
				{/if}
				{#if docker.pre_28}
					<p class="unknown-note" data-testid="pre28">
						<span aria-hidden="true">▲</span> This Docker engine is older than 28.0. On engines before 28.0 with iptables, other machines on your network may be able to reach container ports that are not published. ServerDock has not checked your firewall. Docker 28 and later close this by default.
						<span class="acts"><a href={DOCKER_N13_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></span>
					</p>
				{:else if docker.version_unrecognised}
					<p class="small"><span aria-hidden="true">◌</span> ServerDock does not recognise this version string, so it says nothing about it.</p>
				{/if}
			{:else if dockerFailed || docker}
				<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read Docker's details. Use Refresh to try again.</p>
			{/if}
		</Card>

		<Card id="checks" title="Server checks" testid="checks-card">
			{#if checksFailed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the server checks. Use Refresh to try again.</p>{/if}
			<ul class="rows" role="list">
				{#each checkRows as c (c.id)}
					{@const w = checkState(c.state)}
					<li data-check={c.id}>
						<span aria-hidden="true">{w.symbol}</span>
						<span>{c.title}<span class="small">{@render cmdText(c.detail)}</span></span>
						<span class="st">{w.word}</span>
					</li>
				{/each}
				{#if exposed > 0}
					<li id="exposure-row" data-testid="exposure-row">
						<span aria-hidden="true">▲</span>
						<span>Other containers publish ports<span class="small">{exposed} {exposed === 1 ? 'container' : 'containers'} outside ServerDock</span></span>
						<span class="st">Warning</span>
						<details bind:open={exposureOpen}>
							<summary>What it means that other containers publish ports</summary>
							<p>
								{exposed}
								{exposed === 1 ? 'container publishes a port' : 'containers publish ports'} on this server's address:
								{#each shownContainers as c, i (c.name)}{i > 0 ? ', ' : ''}{c.name} ({portText(c)}){/each}{#if exposed > shownContainers.length || exposure?.truncated}, and more{/if}.
								A service there that uses HTTPS could receive your panel sign-in cookie.
							</p>
							<p class="acts"><a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></p>
						</details>
					</li>
				{:else if exposureFailed}
					<li id="exposure-row" data-testid="exposure-row">
						<span aria-hidden="true">◌</span>
						<span>Other containers publish ports<span class="small">Could not check which other containers publish ports on this server.</span></span>
						<span class="st">Unknown</span>
					</li>
				{:else if exposure}
					<li id="exposure-row" data-testid="exposure-row">
						<span aria-hidden="true">●</span>
						<span>Other containers publish ports<span class="small">No other container publishes a port on this server's address.</span></span>
						<span class="st">OK</span>
					</li>
				{/if}
			</ul>
		</Card>
	</div>

	<div class="row">
		<Card id="shield" title="ShieldDock" testid="shield-card">
			{#snippet actions()}<a href="/shield">Open ShieldDock</a>{/snippet}
			{#if shieldFailed || !shield}
				<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read ShieldDock's checks. Use Refresh to try again.</p>
			{:else}
				<ul class="rows" role="list">
					{#each shield.checks as c (c.id)}
						{@const w = shieldState(c.state)}
						<li data-shield-check={c.id}>
							<span aria-hidden="true">{w.symbol}</span>
							<span>{c.title}<span class="small">{#each shieldCommands(c.detail) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span><span class="small">{sourceText(c)}.{#if shieldDocs(c.docs)}{' '}<a href={shieldDocs(c.docs)} target="_blank" rel="noopener noreferrer">Read about {c.title.toLowerCase()} (opens GitHub)</a>{/if}</span></span>
							<span class="st">{w.word}</span>
						</li>
					{/each}
					<li data-shield-check="access">
						<span aria-hidden="true">{shield.access.unreadable ? '✕' : shield.access.pending ? '…' : shield.access.enabled ? '●' : '○'}</span>
						<span>Panel IP allowlist<span class="small">{accessText(shield.access)}</span></span>
						<span class="st">{shield.access.unreadable ? 'Problem' : shield.access.pending ? 'On trial' : shield.access.enabled ? 'On' : 'Off'}</span>
					</li>
				</ul>
				{#if shield.alerts.length}
					<p class="alerts-title" id="shield-alerts-title"><strong>Open alerts</strong></p>
					<ul class="rows act" role="list" aria-labelledby="shield-alerts-title" data-testid="shield-alerts">
						{#each shield.alerts as a (a.source + a.key)}
							<li><span>{a.title}</span><time class="small" datetime={a.opened_at}>since {clockText(a.opened_at)}</time></li>
						{/each}
					</ul>
				{/if}
			{/if}
		</Card>
	</div>

	<div class="row wide">
		{#if services.length === 0}
			<Card id="empty" title="No services yet" testid="empty-card">
				<p>Deploy an image and ServerDock runs it, checks it is healthy and updates it without taking it offline.</p>
				<p class="acts"><a class="primary" href="/services/new">Deploy an image</a></p>
				<p class="acts"><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the first-deploy guide (opens GitHub)</a></p>
			</Card>
		{:else}
			<Card id="services" title="Services" testid="services-card">
				{#snippet actions()}
					<input class="filter" type="search" aria-label="Filter services" placeholder="Filter…" bind:value={q} oninput={onFilter} autocomplete="off" />
				{/snippet}
				<p class="small count" aria-live="polite" aria-atomic="true" data-testid="filter-count">{shown}</p>
				<ResponsiveTable
					caption="Services on this server"
					hideCaption
					{columns}
					{rows}
					rowKey={(r: Service) => r.service}
					rowLabel={(r: Service) => r.service}
					empty="No service matches the filter."
				>
					{#snippet cell(r: Service, key: string)}
						{#if key === 'service'}
							<a href={servicePath(r)}>{r.service}</a>
						{:else if key === 'status'}
							<StateBadge state={r.state} />
						{:else if key === 'version'}
							<code>{liveVersion(r)}</code>
						{:else if key === 'domain'}
							{#if dlist}{domainOf(r)}{:else}<span aria-hidden="true">◌</span>{' '}unknown{/if}
						{/if}
					{/snippet}
				</ResponsiveTable>
			</Card>
		{/if}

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
	</div>

	{#if settingUpList.length}
		<div class="stack">
			<Card id="setup" title="Domains setting up" testid="setting-up">
				<ul class="rows alist" role="list">
					{#each settingUpList as d (d.name)}
						<li><span aria-hidden="true">…</span><div>{d.service}: {d.name} is setting up HTTPS. <span class="acts"><a href="/services/{d.service}/domains">Open Domains<span class="sr"> for {d.service}</span></a></span></div></li>
					{/each}
				</ul>
			</Card>
		</div>
	{/if}
{/if}

<style>
	.alist > li {
		grid-template-columns: 1.375rem minmax(0, 1fr);
	}
	.count {
		margin: 0 0 0.25rem;
	}
	.alerts-title {
		margin: 0.75rem 0 0.25rem;
		font-size: 0.875rem;
	}
	.count:empty {
		margin: 0;
	}
	p {
		margin: 0 0 0.75rem;
	}
	.unknown-note,
	:global(.kv) + p {
		margin-top: 0.75rem;
	}
</style>
