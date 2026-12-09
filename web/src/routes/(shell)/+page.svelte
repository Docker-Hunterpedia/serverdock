<script lang="ts">
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import { flash } from '../../lib/flow.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../lib/ResponsiveTable.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import { absolute } from '../../lib/time';
	import { ApiError, Cancelled, runAction, signedOutReason } from '../../lib/api';
	import { goto } from '$app/navigation';
	import { domainPath, isPausedName, isSettingUp, listDomains, panelStatus, retryAvailable, splitHeading, stateMark, type Domain, type DomainList, type PanelStatus } from '../../lib/domains';
	import {
		DOCS_URL,
		SEC6_DOCS_URL,
		STATE_ORDER,
		ackDocker,
		attentionChecks,
		attentionOf,
		checkTopic,
		checkWord,
		clockCheck,
		dockerVersionLine,
		deployPath,
		deployStatusInfo,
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
	// The Docker card and its version-change entry: a courtesy like the exposure check, and acknowledged by an admin.
	let docker: DockerInfo | undefined = $state();
	let dockerFailed = $state(false);
	// The server checks (system.checks): a courtesy like the exposure check; the rest of the page shows without them.
	let checks: SystemChecks | undefined = $state();
	let checksFailed = $state(false);
	let ackBusy = $state(false);
	let ackError: string | null = $state(null);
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
		ackError = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing the overview…' : '';
		try {
			// The exposure check is a courtesy: when Docker cannot answer, the rest still shows.
			const [list, exp, dock, chk, dl, pn] = await Promise.all([
				listServices(c.signal),
				getExposure(c.signal).then(
					(x) => ({ ok: true as const, x }),
					(e) => {
						if (e instanceof DOMException && e.name === 'AbortError') throw e;
						return { ok: false as const, x: undefined };
					}
				),
				getDocker(c.signal).then(
					(x) => ({ ok: true as const, x }),
					(e) => {
						if (e instanceof DOMException && e.name === 'AbortError') throw e;
						return { ok: false as const, x: undefined };
					}
				),
				getChecks(c.signal).then(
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
			docker = dock.x;
			dockerFailed = !dock.ok;
			checks = chk.x;
			checksFailed = !chk.ok;
			loadedAt = new Date().toISOString();
			if (announce) {
				// The server checks that need attention count with the services that do.
				const needing = list.filter((s) => attentionOf(s).length > 0).length + attentionChecks(chk.x).length;
				status =
					`Updated. ${list.length} ${list.length === 1 ? 'service' : 'services'}, ${needing} ${needing === 1 ? 'needs' : 'need'} attention.` +
					(exp.ok ? '' : ' Could not check which other containers publish ports.') +
					(chk.ok ? (clockCheck(chk.x) && clockCheck(chk.x)!.state !== 'ok' ? ' The clock status is unknown.' : '') : ' Could not read the server checks.');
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

	let attentionHeading: HTMLElement | undefined = $state();
	const dockerChanged = $derived(!!docker?.changed && !!docker.engine);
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
			// The button that had focus is gone: focus goes to the heading of the list it was in.
			await tick();
			// With no services the whole section goes with the entry: the status is where the result was said.
			if (attentionHeading?.isConnected) attentionHeading.focus();
			else alerts?.focusStatus();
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
		if (p.checklist?.pending) out.push({ key: 'checklist', symbol: '◆', text: `Your sign-in was set up over a self-signed connection, which someone on the network could have watched. Set it up again at https://${p.checklist.domain}.`, href: '/settings/security', hrefText: 'Open the checklist' });
		if (p.domain && p.trusted && p.keep_ip) out.push({ key: 'keepip', symbol: '◇', text: 'Panel on the IP address: The IP address still opens the panel, because "Keep the panel working on the IP address" is on. Turn it off to send it to the domain.', href: '/settings/panel', hrefText: 'Open Panel address' });
		return out;
	});
	const serverItems = $derived(attentionChecks(checks));
	const clock = $derived(clockCheck(checks));
	const clockUnknown = $derived(!!clock && clock.state !== 'ok');
	const anyExtra = $derived(serverItems.length > 0 || checksFailed || domainEntries.length > 0 || !!proxyProblem || panelEntries.length > 0);

	let retryBusy = $state(false);
	async function retryNow(d: Domain) {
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
		attentionHeading?.focus(); // the button may be gone now: focus goes to the section's heading
		retryBusy = false;
	}

	const dockerShown = $derived(!!docker && (docker.available || !!docker.engine));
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

<Alerts error={error ?? ackError} {status} bind:this={alerts} />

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

	{#snippet cmdText(text: string)}{#each withCommands(text) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}{/snippet}

	{#snippet extras()}
		{#if checksFailed}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the server checks. Use Refresh to try again.</p>
		{/if}
		{#if serverItems.length}
			<h3>Server checks</h3>
			<ul class="attention" data-testid="server-attention">
				{#each serverItems as c (c.id)}
					{@const w = checkWord(c.state)}
					<li>
						<span aria-hidden="true">{w.symbol}</span> <strong>{w.word}: {c.title}.</strong>
						{@render cmdText(c.detail)}
						{#if safeDocs(c.docs)}<a href={safeDocs(c.docs)} target="_blank" rel="noopener noreferrer">Read about {checkTopic(c.id)} (opens GitHub)</a>{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if domainEntries.length}
			<h3>Domains</h3>
			<ul class="attention" data-testid="domain-attention">
				{#each domainEntries as e (e.key)}
					{@const d = e.domain!}
					<li>
						<span aria-hidden="true">{e.symbol}</span> {e.text}
						<a href={domainPath(d.service, d.name)}>Open details<span class="sr"> for {d.name}</span></a>
						{#if e.replace && (d.state === 'expired' || d.code === 'byo_expiring' || d.code === 'cert_key_lost')} · <a href="{domainPath(d.service, d.name)}/certificate">Replace certificate<span class="sr"> for {d.name}</span></a>{/if}
						{#if isPausedName(d) && retryAvailable(d)} <button type="button" onclick={() => retryNow(d)} aria-disabled={retryBusy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button>{/if}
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
	{/if}

	{#if services.length > 0 || dockerChanged || anyExtra || clockUnknown}
		<section aria-labelledby="attention-title" class="block">
			<h2 id="attention-title" tabindex="-1" bind:this={attentionHeading}>Needs attention</h2>
			{#if attention.length === 0 && !dockerChanged && !anyExtra}
				{#if clockUnknown}
					<p class="note">The clock status is unknown (see Server).</p>
				{:else}
					<p class="note">Nothing needs attention.</p>
				{/if}
			{/if}
			{#if attention.length > 0 || dockerChanged}
				<ul class="attention" data-testid="needs-attention">
					{#if dockerChanged && docker}
						<li data-testid="docker-changed">
							Docker
							<ul>
								<li>
									<span aria-hidden="true">◆</span> Docker changed from {docker.acknowledged || 'an earlier version'} to {docker.engine} since you last acknowledged it. Check that your services still run as expected.
									<div class="ack"><button type="button" onclick={acknowledge} aria-disabled={ackBusy ? 'true' : undefined}>Acknowledge Docker version change ({docker.engine})</button></div>
								</li>
							</ul>
						</li>
					{/if}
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
	{/if}

	{#if services.length > 0}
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

	<section aria-labelledby="server-title" class="block" data-testid="server-card">
		<h2 id="server-title">Server</h2>
		{#if dockerShown || clock || checksFailed}
			<dl class="facts">
				{#if dockerShown && docker}
					<div><dt>Docker engine</dt><dd>{dockerVersionLine(docker)}{#if !docker.available} <span class="muted">(last read; Docker does not answer now)</span>{/if}</dd></div>
					{#if docker.mem_total_mb}<div><dt>Memory</dt><dd>{docker.mem_total_mb.toLocaleString('en-US')} MB in total</dd></div>{/if}
					{#if docker.ncpu}<div><dt>CPUs</dt><dd>{docker.ncpu}</dd></div>{/if}
				{/if}
				{#if clock}
					<div>
						<dt>Clock</dt>
						<dd>
							{#if clock.state === 'ok'}<span aria-hidden="true">●</span> Synchronised (systemd-timesyncd){:else}{@const w = checkWord(clock.state)}<span aria-hidden="true">{w.symbol}</span> {w.word}. {@render cmdText(clock.detail)}{/if}
						</dd>
					</div>
				{:else if checksFailed}
					<div><dt>Clock</dt><dd><span aria-hidden="true">◌</span> Unknown. The server checks could not be read. Use Refresh to ask again.</dd></div>
				{/if}
			</dl>
		{/if}
		{#if dockerShown && docker}
			{#if docker.binds_enabled && docker.bind_warnings?.length}
				<div class="bindwarn" data-testid="bind-warnings">
					<p><span aria-hidden="true">▲</span> Bind mounts are on, and ServerDock's start found something to fix about the bind roots:</p>
					<ul>{#each docker.bind_warnings as w, i (i)}<li>{w}</li>{/each}</ul>
				</div>
			{/if}
			{#if docker.pre_28}
				<p class="pre28" data-testid="pre28">
					<span aria-hidden="true">▲</span> This Docker engine is older than 28.0. On engines before 28.0 with iptables, other machines on your network may be able to reach container ports that are not published. ServerDock has not checked your firewall. Docker 28 and later close this by default.
					<a href={DOCKER_N13_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a>
				</p>
			{:else if docker.version_unrecognised}
				<p class="note"><span aria-hidden="true">◌</span> ServerDock does not recognise this version string, so it says nothing about it.</p>
			{:else if docker.engine}
				<p class="note">Docker 28.0 or later.</p>
			{/if}
		{:else if dockerFailed || docker}
			<p class="note"><span aria-hidden="true">◌</span> Docker did not answer, so the engine version and this server's memory and CPUs are not known right now. Use Refresh to ask again.</p>
		{/if}
	</section>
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
	#attention-title:focus {
		outline: none;
	}
	.ack {
		margin: 0.25rem 0 0;
	}
	.facts {
		margin: 0 0 0.75rem;
	}
	.facts div {
		display: grid;
		grid-template-columns: minmax(8rem, 12rem) 1fr;
		gap: 0.5rem;
		padding: 0.375rem 0;
		border-bottom: 1px solid var(--border);
	}
	.facts dt {
		color: var(--muted);
	}
	.facts dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.bindwarn {
		border-left: 4px solid var(--border);
		padding-left: 0.75rem;
		font-weight: 600;
		margin: 0 0 0.75rem;
	}
	.bindwarn p {
		margin: 0 0 0.25rem;
	}
	.pre28 {
		border-left: 4px solid var(--border);
		padding-left: 0.75rem;
		font-weight: 600;
	}
	.pre28 a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.muted {
		color: var(--muted);
	}
	.nowrap {
		white-space: nowrap;
	}
</style>
