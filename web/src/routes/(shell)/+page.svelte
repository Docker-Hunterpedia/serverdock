<script lang="ts">
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import Mark from '../../lib/Mark.svelte';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import Card from '../../lib/Card.svelte';
	import { flash } from '../../lib/flow.svelte';
	import { can, isAdmin } from '../../lib/me.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../lib/ResponsiveTable.svelte';
	import Ring from '../../lib/Ring.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import { ApiError, Cancelled, runAction, signedOutReason } from '../../lib/api';
	import { listServers, type ServerRow } from '../../lib/servers';
	import { getMaintenance, type Maintenance } from '../../lib/maintenance';
	import { goto } from '$app/navigation';
	import { domainPath, isPausedName, listDomains, panelStatus, retryAvailable, type DomainList, type PanelStatus } from '../../lib/domains';
	import { listDatabases, type Database } from '../../lib/databases';
	import {
		activityLine,
		attentionEntries,
		checkState,
		clockText,
		factsOf,
		getActivity,
		getHost,
		getTop,
		dismissKey,
		getSetup,
		getPasskeyState,
		type PasskeyState,
		setupSteps,
		ringsOf,
		subtitleOf,
		topRows,
		type TopRow,
		type ActivityItem,
		type Setup,
		type SystemHost,
		type Top
	} from '../../lib/overview';
	import {
		notDone,
		DOCS_URL,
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
		type DockerInfo,
		type Exposure,
		type SystemChecks,
		type Service
	} from '../../lib/services';
	import { GUIDE_TEXT, withCommands } from '../../lib/shield';
	import { collapseRuns } from '../../lib/labels';
	import { absolute } from '../../lib/time';
	import { getShield, type ShieldStatus } from '../../lib/shield';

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
	// Everything but the service list is a courtesy: when one call fails, its card says so and the rest still shows.
	let dlist: DomainList | undefined = $state();
	let panel: PanelStatus | undefined = $state();
	let docker: DockerInfo | undefined = $state();
	let checks: SystemChecks | undefined = $state();
	let host: SystemHost | undefined = $state();
	let databases: Database[] | undefined = $state();
	let panelCertEnd: string | undefined = $state();
	let top: Top | undefined = $state();
	let topFailed = $state(false);
	let activity: ActivityItem[] | undefined = $state();
	let maintenance: Maintenance | undefined = $state();
	let activityFailed = $state(false);
	let shield: ShieldStatus | undefined = $state();
	let serverRows: ServerRow[] | undefined = $state();
	let requests: number | undefined = $state();
	let setup: Setup | undefined = $state();
	let passkeys: PasskeyState | undefined = $state();
	let ackBusy = $state(false);
	let ackError: string | null = $state(null);
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let loadedAt = $state('');
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	// A member's Overview (plan 0039) is the services, the busiest ones and the server's CPU and memory: what only an
	// administrator may read is never asked for, and is not said to be unread.
	const admin = isAdmin();
	const ask = <T,>(action: string, fn: () => Promise<T>) => (can(action) ? soft(fn()) : Promise.resolve({ ok: true as const, x: undefined }));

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
			const [list, exp, dock, chk, dl, pn, hst, act, mnt, shd, dbs, tp, stp, svr, chg] = await Promise.all([
				listServices(c.signal),
				ask('system.exposure', () => getExposure(c.signal)),
				ask('system.docker', () => getDocker(c.signal)),
				ask('system.checks', () => getChecks(c.signal)),
				listDomains(undefined, c.signal).catch((e) => {
					if (e instanceof DOMException && e.name === 'AbortError') throw e;
					return undefined;
				}),
				can('panel.status')
					? panelStatus(c.signal).catch((e) => {
							if (e instanceof DOMException && e.name === 'AbortError') throw e;
							return undefined;
						})
					: undefined,
				ask('system.host', () => getHost(c.signal)),
				ask('activity.recent', () => getActivity(c.signal)),
				ask('system.maintenance', () => getMaintenance(c.signal)),
				ask('shield.status', () => getShield(c.signal)),
				ask('databases.list', () => listDatabases(c.signal)),
				ask('metrics.top', () => getTop(c.signal)),
				ask('overview.setup', () => getSetup(c.signal)),
				ask('servers.list', () => listServers(c.signal)),
				ask('changes.list', () => runAction<{ pending: number }>('changes.list', { brief: true }, c.signal))
			]);
			// The panel's own certificate date is read only when there is no panel domain (a domain's date is in panel.status).
			const cert = pn && !pn.domain ? await soft(runAction<{ not_after?: string }>('system.panel_cert', {}, c.signal)) : undefined;
			// Secure sign-in is read only while the checklist shows; if it cannot be read the item is left out.
			const pkr = stp.x && !stp.x.hidden ? await soft(getPasskeyState(c.signal)) : undefined;
			if (c !== ctrl) return;
			passkeys = pkr?.x;
			dlist = dl;
			panel = pn;
			services = list;
			exposure = exp.x;
			docker = dock.x;
			checks = chk.x;
			host = hst.x;
			databases = dbs.x;
			panelCertEnd = cert?.x?.not_after;
			top = tp.x;
			topFailed = !tp.ok;
			activity = act.x;
			activityFailed = !act.ok;
			maintenance = mnt.x;
			shield = shd.x;
			serverRows = svr.x?.servers;
			requests = chg.x?.pending;
			setup = stp.x;
			loadedAt = new Date().toISOString();
			if (announce) {
				const needing = attentionEntries({ services: list, docker: dock.x, checks: chk.x, exposed: exp.x?.containers.length, domains: admin ? dl : undefined, panel: pn, maintenance: mnt.x, shield: shd.x, servers: svr.x?.servers, requests: chg.x?.pending }).length;
				const n = list.length;
				status =
					`Updated. ${n} ${n === 1 ? 'service' : 'services'}, ${needing === 0 ? 'nothing needs attention' : `${needing} ${needing === 1 ? 'item needs' : 'items need'} attention`}.` +
					(exp.ok ? '' : ' Could not check which other containers publish ports.') +
					(!admin ? '' : chk.ok ? (clockCheck(chk.x) && clockCheck(chk.x)!.state !== 'ok' ? ` The clock status is ${checkState(clockCheck(chk.x)!.state).word.toLowerCase()}.` : '') : ' Could not read the server checks.') +
					(hst.ok && dock.ok && act.ok && shd.ok && dbs.ok && tp.ok && chg.ok ? '' : ' Some details could not be read.');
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
			databases = undefined;
			top = undefined;
			activity = undefined;
			shield = undefined;
			serverRows = undefined;
			setup = undefined;
			passkeys = undefined;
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
			ackError = e.status === 409 ? 'The Docker engine is not the version that was shown: it changed again. Use Refresh, then acknowledge the new version.' : notDone('Could not acknowledge the Docker version: ', e);
			await tick();
			alerts?.focus();
		} finally {
			ackBusy = false;
		}
	}

	// ---- Dismiss for notices and Hide for the checklist (plan 0020 D7, D8): stored on the server, for every browser ----
	let dismissBusy = $state(false);
	async function dismissNotice(e: { key: string; text: string; dismissKey?: string }) {
		if (!e.dismissKey || dismissBusy || !maintenance) return;
		dismissBusy = true;
		ackError = null;
		try {
			await dismissKey(e.dismissKey);
			maintenance = { ...maintenance, attention: maintenance.attention.filter((a) => a.dismiss_key !== e.dismissKey) };
			status = `Dismissed: "${e.text}" It stays hidden in every browser. Show it again in Settings › Backups.`;
			await tick();
			const next = document.querySelector<HTMLElement>('[data-testid="needs-attention"] [data-dismiss]');
			if (next) next.focus();
			else if (!focusAttention()) document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
		} catch (err) {
			if (err instanceof ApiError && err.status === 401) await loadErrorMessage(err);
			else {
				status = '';
				ackError = `${err instanceof ApiError ? notDone('Not dismissed: ', err) : 'Not dismissed.'} The notice is still shown; try again.`;
				await tick();
				alerts?.focus();
			}
		} finally {
			dismissBusy = false;
		}
	}
	async function hideSetup() {
		if (dismissBusy) return;
		dismissBusy = true;
		ackError = null;
		try {
			await dismissKey('getting_started');
			if (setup) setup = { ...setup, hidden: true };
			status = 'Checklist hidden. The pages it linked to are in Settings.';
			await tick();
			document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
		} catch (err) {
			if (err instanceof ApiError && err.status === 401) await loadErrorMessage(err);
			else {
				status = '';
				ackError = `${err instanceof ApiError ? notDone('Not hidden: ', err) : 'Not hidden.'} The checklist is still shown; try again.`;
				await tick();
				alerts?.focus();
			}
		} finally {
			dismissBusy = false;
		}
	}
	const steps = $derived(setupSteps(setup, passkeys));

	// The domain entries offer certificate work, so a member sees them on the service's Domains tab only.
	const entries = $derived(attentionEntries({ services, docker, checks, exposed: exposure?.containers.length, domains: admin ? dlist : undefined, panel, maintenance, shield, servers: serverRows, requests }));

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

	// ---- the cards' view models ----
	const rings = $derived(ringsOf(host).filter((r) => admin || r.key === 'cpu' || r.key === 'memory'));
	const now = $derived(new Date(host?.sampled_at ?? (loadedAt || Date.now())));
	const facts = $derived(factsOf({ services, databases, docker, panel, panelCertEnd, host, now }).filter((f) => admin || f.key === 'services' || f.key === 'databases'));
	const sub = $derived(subtitleOf(host));
	const busiest = $derived(topRows(top, services ?? []));
	const topColumns = [
		{ key: 'service', label: 'Service' },
		{ key: 'status', label: 'Status' },
		{ key: 'cpu', label: 'CPU' },
		{ key: 'mem', label: 'Memory' }
	];
	const lines = $derived(collapseRuns(activity ?? []).map((it, i) => ({ ...activityLine(it, i, dlist?.domains), n: it.n, from: it.from })));
</script>

<svelte:head>
	<title>Overview · ServerDock</title>
</svelte:head>

{#if unrecorded}
	<div role="alert" class="banner">
		<p><StatusIcon name="error" /> The audit record for this action could not be written. It went through, but check the server's disk and logs.</p>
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
			<p class="sub">{#if sub.at && !error}{sub.lead}{sub.lead ? ' · ' : ''}updated <time datetime={sub.at.iso}>{sub.at.text}</time>{:else}{error ? 'Last loaded' : 'Loaded'} <time datetime={loadedAt}>{clockText(loadedAt)}</time>{/if}</p>
		{/if}
	</div>
	<div class="actions">
		<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
		{#if admin}<a class="primary" href="/services/new">New service</a>{/if}
	</div>
</div>

<Alerts error={error ?? ackError} {status} bind:this={alerts} />


{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the overview. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the overview…</p>
{:else}
	{#if steps}
		{@const doneN = steps.filter((x) => x.done).length}
		<div class="stack">
			<Card id="gs" title="Getting started: {doneN} of {steps.length} done" testid="getting-started">
				{#snippet actions()}<button type="button" class="quiet" onclick={hideSetup} aria-disabled={dismissBusy ? 'true' : undefined}>Hide this checklist</button>{/snippet}
				<meter class="gsbar" aria-hidden="true" min="0" max={steps.length} value={doneN}></meter>
				<ol class="steps" role="list">
					{#each steps as st (st.id)}
						<li class:done={st.done}>
							<span class="st"><span aria-hidden="true">{st.done ? '✓' : '○'}</span> {st.done ? 'Done' : 'To do'}</span>
							<b>{st.title}</b>
							{#if st.why}<span class="why">{st.why}</span>{/if}
							{#if st.link}<a href={st.link.href}>{st.link.text}{#if st.link.sr}<span class="sr">{st.link.sr}</span>{/if}</a>{/if}
						</li>
					{/each}
				</ol>
				<p class="foot">Two-factor sign-in was set up when you created the admin account. A hidden checklist stays hidden in every browser.</p>
			</Card>
		</div>
	{/if}

	<dl class="facts">
		{#each facts as f (f.key)}
			<div data-fact={f.key}>
				<dt>{f.label}</dt>
				<dd>
					{#if f.href}<a href={f.href}>{f.text}</a>{:else}<span class="fv">{f.text}</span>{/if}
					{#if f.sub.length}<span class="small">{#each f.sub as p, i (i)}{#if typeof p === 'string'}{p}{:else}<time datetime={p.iso}>{p.text}</time>{/if}{/each}</span>{/if}
				</dd>
			</div>
		{/each}
	</dl>

	<section class="usage" aria-labelledby="usage-title">
		<h2 id="usage-title" class="sr">Server usage</h2>
		{#each rings as r (r.key)}<Ring ring={r} />{/each}
	</section>

	{#if entries.length > 0}
		<div class="stack">
			<Card id="attention" title="Needs attention">
				<ul class="rows alist" role="list" data-testid="needs-attention">
					{#each entries as e (e.key)}
						<li data-kind={e.kind}>
							<Mark symbol={e.symbol} icon={e.icon} />
							<div>
								{#if e.notice}<span class="wordtag">Notice</span>{/if}
								{#if e.kind === 'service' && e.service}
									<a href={servicePath(e.service)}>{e.service.service}</a>: {e.text}
								{:else if e.kind === 'check' && e.check}
									<strong>{e.text}</strong>
									<div class="acts"><a href={e.href}>{e.hrefText}<span class="sr">: {e.check.title}</span></a>{#if safeDocs(e.check.docs)}<a href={safeDocs(e.check.docs)} target="_blank" rel="noopener noreferrer">Read about {checkTopic(e.check.id)} (opens GitHub)</a>{/if}</div>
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
									{#if e.warning}<span class="sr">Warning: </span>{/if}<span>{#each withCommands(e.text) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span>
									{#if e.href || e.dismissKey}
										<div class="acts">
											{#if e.href}<a href={e.href} target={e.external ? '_blank' : undefined} rel={e.external ? 'noopener noreferrer' : undefined}>{e.hrefText}{#if e.kind === 'proxy'}<span class="sr"> (choose a service)</span>{/if}</a>{/if}
											{#if e.guide}<a href={e.guide} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}<span class="sr">: Restart needed</span></a>{/if}
											{#if e.dismissKey}<button type="button" data-dismiss aria-label="Dismiss: {e.text}" onclick={() => dismissNotice(e)} aria-disabled={dismissBusy ? 'true' : undefined}>Dismiss</button>{/if}
										</div>
									{/if}
								{/if}
							</div>
						</li>
					{/each}
				</ul>
			</Card>
		</div>
	{/if}

	<div class="row wide">
		{#if services.length === 0}
			<Card id="empty" title="No services yet" testid="empty-card">
				{#if admin}
					<p>Deploy an image and ServerDock runs it, checks it is healthy and updates it without taking it offline.</p>
					<p class="acts"><a class="primary" href="/services/new">Deploy an image</a></p>
					<p class="acts">Or start from <a href="/compose">a Compose stack</a> or <a href="/databases/new">a database</a>.</p>
					<p class="acts"><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the first-deploy guide (opens GitHub)</a></p>
				{:else}
					<p>There is nothing to run yet. An administrator creates services.</p>
				{/if}
			</Card>
		{:else}
			<Card id="busiest" title="Busiest services" testid="busiest-card">
				{#if topFailed || !top}
					<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the busiest services. Use Refresh to try again.</p>
				{:else if !top.collected}
					<p class="note">Not collected on this server.</p>
				{:else if busiest.length === 0}
					<p class="note">No samples yet: nothing ran in the last minute.</p>
				{:else}
					<ResponsiveTable caption="Busiest services" hideCaption columns={topColumns} rows={busiest} rowKey={(r: TopRow) => r.service} rowLabel={(r: TopRow) => r.service} empty="">
						{#snippet cell(r: TopRow, key: string)}
							{#if key === 'service'}
								<a href={servicePath(r)}>{r.service}</a>
							{:else if key === 'status'}
								{#if r.state}<StateBadge state={r.state} instances={r.instances} />{:else}<span aria-hidden="true">◌</span>{' '}Unknown{/if}
							{:else if key === 'cpu'}
								{#if r.cpu === '◌'}<span aria-hidden="true">◌</span><span class="sr">Unknown</span>{:else}{r.cpu}<span class="sr"> of one core</span>{/if}
							{:else if r.mem === '◌'}<span aria-hidden="true">◌</span><span class="sr">Unknown</span>{:else}{r.mem}{/if}
						{/snippet}
					</ResponsiveTable>
				{/if}
				<p class="acts more"><a href="/services">All {services.length} {services.length === 1 ? 'service' : 'services'}</a></p>
			</Card>
		{/if}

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
	.quiet {
		border-color: transparent;
		background: none;
		text-decoration: underline;
		text-underline-offset: 3px;
	}
	.gsbar {
		display: block;
		width: 100%;
		height: 0.5rem;
		margin: 0 0 0.75rem;
	}
	.steps {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.steps li {
		display: grid;
		grid-template-columns: 6rem minmax(0, 14rem) minmax(0, 1fr) auto;
		gap: 0.25rem 0.75rem;
		align-items: center;
		padding: 0.5rem 0;
		border-top: 1px solid var(--line);
	}
	.steps li:first-child {
		border-top: 0;
	}
	.st {
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.why {
		color: var(--muted);
		font-size: 0.875rem;
	}
	.steps a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.foot {
		color: var(--muted);
		font-size: 0.8125rem;
		margin: 0.5rem 0 0;
	}
	@media (max-width: 45rem) {
		.steps li {
			grid-template-columns: 5.5rem minmax(0, 1fr);
		}
		.steps li > .why,
		.steps li > a {
			grid-column: 2;
		}
	}
	.wordtag {
		display: inline-block;
		border: 1px dashed var(--text);
		border-radius: 0.375rem;
		padding: 0 0.375rem;
		margin-right: 0.375rem;
		font-size: 0.75rem;
		font-weight: 700;
	}
	.alist > li {
		grid-template-columns: 1.375rem minmax(0, 1fr);
	}
	/* Four usage bars from 900 px, two below (plan 0017 D6), while each card keeps 10 rem: with large text they wrap. */
	.usage {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, max(10rem, calc(50% - 0.375rem))), 1fr));
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	@media (min-width: 56.25rem) {
		.usage {
			grid-template-columns: repeat(auto-fit, minmax(max(10rem, calc(25% - 0.5625rem)), 1fr));
		}
	}
	.facts {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 10.5rem), 1fr));
		gap: 0.75rem;
		margin: 0 0 0.75rem;
	}
	.facts > div {
		padding: 0.875rem 1.25rem;
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		min-width: 0;
	}
	.facts dt {
		font-size: 0.8125rem;
		font-weight: 550;
		color: var(--muted);
	}
	.facts dd {
		margin: 0;
		font-weight: 650;
		font-size: 1.25rem;
		letter-spacing: -0.01em;
		overflow-wrap: anywhere;
	}
	.facts dd a,
	.fv {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		text-decoration-color: transparent;
	}
	.facts dd a:hover {
		text-decoration-color: currentColor;
	}
	.facts .small {
		display: block;
		font-weight: 400;
		font-size: 0.8125rem;
		letter-spacing: 0;
	}
	.more {
		margin: 0.5rem 0 0;
	}
	p {
		margin: 0 0 0.75rem;
	}
</style>
