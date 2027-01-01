<script lang="ts">
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import Mark from '../../lib/Mark.svelte';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import Card from '../../lib/Card.svelte';
	import { flash } from '../../lib/flow.svelte';
	import { can, isAdmin } from '../../lib/me.svelte';
	import Icon from '../../lib/Icon.svelte';
	import NewProject from '../../lib/NewProject.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import ProjectCard from '../../lib/ProjectCard.svelte';
	import ViewToggle from '../../lib/ViewToggle.svelte';
	import { groupProjects } from '../../lib/projects';
	import type { ProjectRef } from '../../lib/environments';
	import { isDeploying } from '../../lib/serviceslist';
	import { ApiError, runAction, signedOutReason } from '../../lib/api';
	import { listServers, type ServerRow } from '../../lib/servers';
	import { getMaintenance, type Maintenance } from '../../lib/maintenance';
	import { goto } from '$app/navigation';
	import { domainPath, isPausedName, listDomains, panelStatus, retryAvailable, type DomainList, type PanelStatus } from '../../lib/domains';
	import {
		attentionEntries,
		checkState,
		clockText,
		dismissKey,
		getSetup,
		getPasskeyState,
		type PasskeyState,
		setupSteps,
		type Setup
	} from '../../lib/overview';
	import {
		notDone,
		DOCS_URL,
		ackDocker,
		attentionOf,
		checkTopic,
		clockCheck,
		getDocker,
		getChecks,
		getExposure,
		listProjectRefs, listServices,
		loadErrorMessage,
		safeDocs,
		servicePath,
		type DockerInfo,
		type Exposure,
		type SystemChecks,
		type Service
	} from '../../lib/services';
	import { GUIDE_TEXT, withCommands } from '../../lib/shield';
	import { absolute } from '../../lib/time';
	import { getShield, type ShieldStatus } from '../../lib/shield';
	import { hostFix } from '../../lib/fixes';
	import { hostStatus, type HostStatus } from '../../lib/hostupdates';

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
	let maintenance: Maintenance | undefined = $state();
	let shield: ShieldStatus | undefined = $state();
	let host: HostStatus | undefined = $state();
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
		status = announce ? 'Refreshing the projects…' : '';
		try {
			const [list, exp, dock, chk, dl, pn, mnt, shd, stp, svr, chg, prj] = await Promise.all([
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
				ask('system.maintenance', () => getMaintenance(c.signal)),
				ask('shield.status', () => getShield(c.signal)),
				ask('overview.setup', () => getSetup(c.signal)),
				ask('servers.list', () => listServers(c.signal)),
				ask('changes.list', () => runAction<{ pending: number }>('changes.list', { brief: true }, c.signal)),
				ask('projects.list', () => listProjectRefs(c.signal))
			]);
			// Secure sign-in is read only while the checklist shows; if it cannot be read the item is left out.
			// Whether the panel can install or restart is read only when a warning would offer it.
			const fixable = can('host.updates_status') && shd.x?.checks.some((x) => hostFix(x, undefined));
			const [pkr, hu] = await Promise.all([stp.x && !stp.x.hidden ? soft(getPasskeyState(c.signal)) : undefined, fixable ? soft(hostStatus(c.signal)) : undefined]);
			if (c !== ctrl) return;
			passkeys = pkr?.x;
			dlist = dl;
			panel = pn;
			services = list;
			exposure = exp.x;
			docker = dock.x;
			checks = chk.x;
			maintenance = mnt.x;
			shield = shd.x;
			host = hu?.x;
			serverRows = svr.x?.servers;
			requests = chg.x?.pending;
			refs = prj.x ?? [];
			setup = stp.x;
			loadedAt = new Date().toISOString();
			if (announce) {
				const needing = attentionEntries({ services: list, docker: dock.x, checks: chk.x, exposed: exp.x?.containers.length, domains: admin ? dl : undefined, panel: pn, maintenance: mnt.x, shield: shd.x, servers: svr.x?.servers, requests: chg.x?.pending }).length;
				const n = list.length;
				status =
					`Updated. ${n} ${n === 1 ? 'service' : 'services'}, ${needing === 0 ? 'nothing needs attention' : `${needing} ${needing === 1 ? 'item needs' : 'items need'} attention`}.` +
					(exp.ok ? '' : ' Could not check which other containers publish ports.') +
					(!admin ? '' : chk.ok ? (clockCheck(chk.x) && clockCheck(chk.x)!.state !== 'ok' ? ` The clock status is ${checkState(clockCheck(chk.x)!.state).word.toLowerCase()}.` : '') : ' Could not read the server checks.') +
					(dock.ok && shd.ok && chg.ok ? '' : ' Some details could not be read.');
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
			shield = undefined;
			host = undefined;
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
	const entries = $derived(attentionEntries({ services, docker, checks, exposed: exposure?.containers.length, domains: admin ? dlist : undefined, panel, maintenance, shield, host, servers: serverRows, requests }));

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

	// ---- the projects ----
	let newProject: NewProject | undefined = $state();
	let query = $state('');
	type Show = 'all' | 'deploying' | 'attention';
	let refs: ProjectRef[] = $state.raw([]);
	let show: Show = $state('all');
	const attn = (s: Service) => attentionOf(s).length > 0;
	const projects = $derived(groupProjects(services ?? [], attn, refs));
	const deploying = $derived((services ?? []).filter(isDeploying));
	const failed = $derived((services ?? []).filter((s) => s.last_deploy?.status === 'failed'));
	const running = $derived((services ?? []).filter((s) => s.state === 'running').length);
	const troubled = $derived(projects.filter((p) => p.bad > 0).length);
	const busy = $derived(projects.filter((p) => p.deploying > 0).length);
	const chips = $derived([
		{ key: 'all' as Show, label: 'All', n: projects.length },
		{ key: 'deploying' as Show, label: 'Deploying', n: busy },
		{ key: 'attention' as Show, label: 'Needs attention', n: troubled }
	]);
	const q = $derived(query.trim().toLowerCase());
	const shown = $derived(
		projects.filter((p) => (show === 'all' || (show === 'deploying' ? p.deploying > 0 : p.bad > 0)) && (q === '' || p.name.toLowerCase().includes(q) || p.title.toLowerCase().includes(q) || p.services.some((s) => `${s.name} ${s.image_ref} ${s.domains?.map((d) => d.name).join(' ') ?? ''}`.toLowerCase().includes(q))))
	);
	const connected = $derived((serverRows ?? []).filter((s) => s.status === 'connected' || s.kind === 'local').length);
	const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`;
	const named = (l: Service[]) => l.slice(0, 2).map((s) => s.service).join(', ') + (l.length > 2 ? ` and ${l.length - 2} more` : '');
</script>

<svelte:head>
	<title>Projects · ServerDock</title>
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

{#if admin}<NewProject bind:this={newProject} taken={projects.map((p) => p.name)} />{/if}

<div class="head">
	<div>
		<p class="eyebrow">ServerDock</p>
		<PageHeading>Your projects</PageHeading>
	</div>
	<div class="actions">
		<button type="button" onclick={() => !loading && load(true)} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
		{#if admin}
			<a class="button" href="/compose">Import a Compose file</a>
			<button type="button" class="primary" onclick={() => newProject?.open()}><Icon name="plus" /> Create project</button>
		{/if}
	</div>
</div>

<Alerts error={error ?? ackError} {status} bind:this={alerts} />


{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the projects. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the projects…</p>
{:else}
	{#if steps}
		{const doneN = $derived(steps.filter((x) => x.done).length)}
		<div class="stack">
			<Card id="gs" title="Getting started: {doneN} of {steps.length} done" testid="getting-started">
				{#snippet actions()}<button type="button" class="quiet" onclick={hideSetup} aria-disabled={dismissBusy ? 'true' : undefined}>Hide this checklist</button>{/snippet}
				<meter class="gsbar" aria-hidden="true" min="0" max={steps.length} value={doneN}></meter>
				<ol class="steps" role="list">
					{#each steps as st (st.id)}
						<li class={{ done: st.done }}>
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

	<dl class="strip">
		<div data-fact="services">
			<dt>Services</dt>
			<dd><a class="fig" href="/services">{services.length}</a><span class="small">{running} running in {count(projects.length, 'project')}</span></dd>
		</div>
		<div data-fact="deploying">
			<dt>Deploying</dt>
			<dd>{#if deploying.length}<a class="fig" href="/services?show=deploying">{deploying.length}</a>{:else}<span class="fig">0</span>{/if}<span class="small">{deploying.length ? named(deploying) : 'Nothing in progress'}</span></dd>
		</div>
		<div data-fact="failed">
			<dt>Failed deploys</dt>
			<dd>{#if failed.length}<a class="fig bad" href="/services?show=attention">{failed.length}</a>{:else}<span class="fig">0</span>{/if}<span class="small">{failed.length ? named(failed) : 'The last deploy of every service went well'}</span></dd>
		</div>
		{#if admin}
			<div data-fact="servers">
				<dt>Servers</dt>
				<dd>{#if serverRows}<a class="fig" href="/infrastructure">{serverRows.length}</a><span class="small">{connected === serverRows.length ? 'All connected' : `${connected} connected`}</span>{:else}<span class="fig"><span aria-hidden="true">◌</span><span class="sr">Unknown</span></span><span class="small">Could not be read</span>{/if}</dd>
			</div>
		{/if}
	</dl>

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
									{#if e.href}<div class="acts"><a href={e.href}>{e.hrefText}<span class="sr"> ({e.service.service})</span></a></div>{/if}
								{:else if e.kind === 'check' && e.check}
									<strong>{e.text}</strong>
									{#if e.fix?.button}
										<div class="acts"><a class="button" href={e.fix.button.href}>{e.fix.button.label}<span class="sr">{e.fix.button.sr}</span></a></div>
									{:else}
										<div class="acts"><a href={e.href}>{e.hrefText}<span class="sr">: {e.check.title}</span></a>{#if safeDocs(e.check.docs)}<a href={safeDocs(e.check.docs)} target="_blank" rel="noopener noreferrer">Read about {checkTopic(e.check.id)} (opens the website)</a>{/if}</div>
									{/if}
								{:else if e.kind === 'docker' && docker}
									{e.text}
									<div class="acts"><button type="button" onclick={acknowledge} aria-disabled={ackBusy ? 'true' : undefined}>Acknowledge Docker version change ({docker.engine})</button></div>
								{:else if e.kind === 'domain' && e.domain}
									{const d = $derived(e.domain)}
									{e.text}
									<div class="acts">
										<a href={domainPath(d.service, d.name)}>Open details<span class="sr"> for {d.name}</span></a>
										{#if e.replace && (d.state === 'expired' || d.code === 'byo_expiring' || d.code === 'cert_key_lost')}<a href="{domainPath(d.service, d.name)}/certificate">Replace certificate<span class="sr"> for {d.name}</span></a>{/if}
										{#if isPausedName(d) && retryAvailable(d)}<button type="button" onclick={() => retryNow(d)} aria-disabled={retryBusy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button>{/if}
									</div>
								{:else}
									{#if e.warning}<span class="sr">Warning: </span>{/if}<span class="say">{#each withCommands(e.text) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span>
									{#if e.fix?.note}<span class="fixnote" data-testid="fix-note">{#each withCommands(e.fix.note) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span>{/if}
									{#if e.href || e.dismissKey || e.fix?.button || e.guide}
										<div class="acts">
											{#if e.fix?.button}<a class="button" href={e.fix.button.href}>{e.fix.button.label}</a>{/if}
											{#if e.href}<a href={e.href} target={e.external ? '_blank' : undefined} rel={e.external ? 'noopener noreferrer' : undefined}>{e.hrefText}{#if e.kind === 'proxy'}<span class="sr"> (choose a service)</span>{/if}</a>{/if}
											{#if e.guide}<a href={e.guide} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}<span class="sr">: {e.text.split(':')[0]}</span></a>{/if}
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

	{#if services.length === 0}
		<Card id="empty" title="No services yet" testid="empty-card">
			{#if admin}
				<p>Deploy an image and ServerDock runs it, checks it is healthy and updates it without taking it offline.</p>
				<p class="acts"><button type="button" class="primary" onclick={() => newProject?.open()}>Create your first project</button></p>
				<p class="acts">Or start from <a href="/services/new">an image</a>, <a href="/compose">a Compose stack</a> or <a href="/databases/new">a database</a>.</p>
				<p class="acts"><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the first-deploy guide (opens the website)</a></p>
			{:else}
				<p>There is nothing to run yet. An administrator creates services.</p>
			{/if}
		</Card>
	{:else}
		<div class="toolbar" role="group" aria-label="Filter projects">
			<label class="sr" for="proj-q">Search projects and services</label>
			<input class="search" id="proj-q" type="search" placeholder="Search projects and services" bind:value={query} autocomplete="off" spellcheck="false" />
			<ul class="chips" role="list">
				{#each chips as c (c.key)}
					<li><button type="button" class="chip" aria-pressed={show === c.key} onclick={() => (show = c.key)}>{c.label}{' '}<span class="n">{c.n}</span></button></li>
				{/each}
			</ul>
			<div class="right"><ViewToggle /></div>
		</div>
		<p class="sr" role="status">{q || show !== 'all' ? `Showing ${shown.length} of ${count(projects.length, 'project')}` : ''}</p>
		<ul class="grid" role="list" data-testid="projects">
			{#each shown as p (p.name)}<li><ProjectCard {p} now={Date.parse(loadedAt)} /></li>{/each}
		</ul>
		{#if shown.length === 0}<p class="note">No project matches. <button type="button" class="link" onclick={() => ((query = ''), (show = 'all'))}>Clear the filter</button></p>{/if}
	{/if}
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
		align-items: center;
	}
	/* What to do is at the end of the line, where there is room. */
	@media (min-width: 56.25rem) {
		.alist > li {
			padding: 0.25rem 0;
			min-height: 2.75rem;
		}
		.alist > li > div {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
		}
		/* A long sentence wraps beside its buttons, not over a row of them. */
		.alist .say {
			flex: 1 1 16rem;
			min-width: 0;
		}
		.alist .acts {
			margin-left: auto;
		}
	}
	.fixnote {
		display: block;
		flex-basis: 100%;
		color: var(--muted);
	}
	.right {
		margin-left: auto;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 19rem), 1fr));
		gap: 0.875rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	p {
		margin: 0 0 0.75rem;
	}
</style>
