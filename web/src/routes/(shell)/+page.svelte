<script lang="ts">
	import RefreshButton from '../../lib/RefreshButton.svelte';
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import Mark from '../../lib/Mark.svelte';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../lib/Alerts.svelte';
	import Card from '../../lib/Card.svelte';
	import { flash } from '../../lib/flow.svelte';
	import { can, isAdmin } from '../../lib/me.svelte';
	import Icon from '../../lib/Icon.svelte';
	import type { NavIcon } from '../../lib/Icon.svelte';
	import NewProject from '../../lib/NewProject.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';
	import Empty from '../../lib/Empty.svelte';
	import RecentDeploys, { type Recent } from '../../lib/RecentDeploys.svelte';
	import { groupProjects } from '../../lib/projects';
	import type { ProjectRef } from '../../lib/environments';
	import { isDeploying } from '../../lib/serviceslist';
	import { waiting } from '../../lib/waiting.svelte';
	import { attention, fold, forgetSolved, hideLine, isHidden, showAll } from '../../lib/attention.svelte';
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
	let recent: Recent[] | undefined = $state();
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

	// A member's Home (plan 0039) is the services and the deploys: what only an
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
		status = announce ? 'Refreshing…' : '';
		try {
			const [list, exp, dock, chk, dl, pn, mnt, shd, stp, svr, chg, prj, dep] = await Promise.all([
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
				ask('projects.list', () => listProjectRefs(c.signal)),
				ask('deploys.recent', () => runAction<{ deploys: Recent[] }>('deploys.recent', { limit: 8 }, c.signal))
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
			recent = dep.x?.deploys;
			setup = stp.x;
			await tick();
			if (exp.ok && dock.ok && chk.ok && shd.ok && svr.ok && chg.ok && mnt.ok && (dl || !admin)) forgetSolved(entries);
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
			recent = undefined;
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

	/** Hides one line in this browser. */
	async function hide(e: { key: string; text: string }) {
		hideLine(e);
		status = `Hidden in this browser: "${e.text}" It shows again when it changes.`;
		await tick();
		const next = document.querySelector<HTMLElement>('[data-testid="needs-attention"] [data-hide]');
		if (next) next.focus();
		else focusAttention();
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
	const listed = $derived(entries.filter((e) => !isHidden(e)));
	// The bell's dot shows only what a page has read.
	$effect(() => {
		if (services) waiting.n = listed.length;
	});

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

	// ---- the figures ----
	let newProject: NewProject | undefined = $state();
	let refs: ProjectRef[] = $state.raw([]);
	const attn = (s: Service) => attentionOf(s).length > 0;
	const projects = $derived(groupProjects(services ?? [], attn, refs));
	const deploying = $derived((services ?? []).filter(isDeploying));
	const failed = $derived((services ?? []).filter((s) => s.last_deploy?.status === 'failed'));
	const apart = $derived((serverRows ?? []).filter((s) => s.status !== 'connected' && s.kind !== 'local').length);
	const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`;
	type Figure = { fact: string; label: string; icon: NavIcon; href: string; value: string; line: string; tone?: string };
	const figures = $derived.by((): Figure[] => {
		const out: Figure[] = [
			{ fact: 'services', label: 'Services', icon: 'services', href: '/services', value: `${services?.length ?? 0}`, line: `across ${count(projects.length, 'project')}` },
			{
				fact: 'deploying',
				label: 'Deploying',
				icon: 'up',
				href: deploying.length ? '/services?show=deploying' : '/services',
				value: `${deploying.length}`,
				line: deploying.length === 0 ? 'nothing in progress' : `${deploying[0].service}${deploying.length > 1 ? ` and ${deploying.length - 1} more` : ''}`,
				tone: deploying.length ? 'busy' : ''
			},
			{
				fact: 'failed',
				label: 'Failed',
				icon: 'stop',
				href: failed.length ? '/services?show=attention' : '/services',
				value: `${failed.length}`,
				line: failed.length === 0 ? 'no failed deploys' : failed.length === 1 ? 'last deploy failed' : 'last deploys failed',
				tone: failed.length ? 'bad' : ''
			}
		];
		if (admin)
			out.push({
				fact: 'servers',
				label: 'Servers',
				icon: 'servers',
				href: '/servers',
				value: serverRows ? `${serverRows.length}` : 'unknown',
				line: !serverRows ? 'could not be read' : apart === 0 ? 'all connected' : `${apart} not connected`,
				tone: !serverRows ? '' : apart ? 'bad' : 'ok'
			});
		return out;
	});
	/** The icon of what a row of Needs attention opens. */
	const opens = (href: string) => (href.includes('/deploys') ? 'list' : href.includes('/logs') ? 'terminal' : href.includes('/shield') || href.includes('/servers') ? 'shield' : 'chevron');
</script>

<svelte:head>
	<title>Home · ServerDock</title>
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
		<PageHeading>Home</PageHeading>
	</div>
	<div class="actions">
		<RefreshButton onclick={() => !loading && load(true)} busy={loading} />
		{#if admin}
			<button type="button" class="primary" onclick={() => newProject?.open()}><Icon name="plus" /> Create project</button>
		{/if}
	</div>
</div>

<Alerts error={error ?? ackError} {status} bind:this={alerts} />


{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the page. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading…</p>
{:else}
	<ul class="figures" role="list" aria-label="In numbers">
		{#each figures as f (f.fact)}
			<li data-fact={f.fact}>
				<a href={f.href}>
					<span class="cap"><Icon name={f.icon} />{f.label}</span>
					<span class={['num', { word: f.value === 'unknown' }]}>{f.value}</span>
					<span class="line">{#if f.tone}<span class={['dot', f.tone]} aria-hidden="true"></span>{/if}{f.line}</span>
				</a>
			</li>
		{/each}
	</ul>

	{#if entries.length > 0}
		<div class="stack">
			<Card id="attention" title="Needs attention" count={entries.length} folded={attention.folded || listed.length === 0}>
				{#snippet actions()}
					{#if entries.length > listed.length}<button type="button" class="quiet" onclick={async () => { showAll(); await tick(); focusAttention(); }}>{entries.length - listed.length} hidden · Show</button>{/if}
					{#if listed.length > 0}<button type="button" class="quiet fold" aria-expanded={!attention.folded} aria-controls="attention-body" title={attention.folded ? 'Open' : 'Fold'} onclick={() => fold(!attention.folded)}><Icon name="chevron" /><span class="sr">Needs attention, the list</span></button>{/if}
				{/snippet}
				<ul class="rows alist" role="list" data-testid="needs-attention">
					{#each listed as e (e.key)}
						<li data-kind={e.kind}>
							<Mark symbol={e.symbol} icon={e.icon} />
							<div>
								{#if e.notice}<span class="wordtag">Notice</span>{/if}
								{#if e.kind === 'service' && e.service}
									<span class="say"><a href={servicePath(e.service)}>{e.service.service}</a>: {e.text}</span>
									{#if e.href}<div class="acts"><a class="button line-button" href={e.href}><Icon name={opens(e.href)} />{e.hrefText}<span class="sr"> ({e.service.service})</span></a></div>{/if}
								{:else if e.kind === 'check' && e.check}
									<strong>{e.text}</strong>
									{#if e.fix?.button}
										<div class="acts"><a class="button line-button" href={e.fix.button.href}><Icon name={opens(e.fix.button.href)} />{e.fix.button.label}<span class="sr">{e.fix.button.sr}</span></a></div>
									{:else}
										<div class="acts"><a href={e.href}>{e.hrefText}<span class="sr">: {e.check.title}</span></a>{#if safeDocs(e.check.docs)}<a href={safeDocs(e.check.docs)} target="_blank" rel="noopener noreferrer">Read about {checkTopic(e.check.id)} (opens the website)</a>{/if}</div>
									{/if}
								{:else if e.kind === 'docker' && docker}
									{e.text}
									<div class="acts"><button type="button" class="line-button" onclick={acknowledge} aria-disabled={ackBusy ? 'true' : undefined}>Acknowledge Docker version change ({docker.engine})</button></div>
								{:else if e.kind === 'domain' && e.domain}
									{const d = $derived(e.domain)}
									{e.text}
									<div class="acts">
										<a href={domainPath(d.service, d.name)}>Open details<span class="sr"> for {d.name}</span></a>
										{#if e.replace && (d.state === 'expired' || d.code === 'byo_expiring' || d.code === 'cert_key_lost')}<a href="{domainPath(d.service, d.name)}/certificate">Replace certificate<span class="sr"> for {d.name}</span></a>{/if}
										{#if isPausedName(d) && retryAvailable(d)}<button type="button" class="line-button" onclick={() => retryNow(d)} aria-disabled={retryBusy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button>{/if}
									</div>
								{:else}
									{#if e.warning}<span class="sr">Warning: </span>{/if}<span class="say">{#each withCommands(e.text) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span>
									{#if e.fix?.note}<span class="fixnote" data-testid="fix-note">{#each withCommands(e.fix.note) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}</span>{/if}
									{#if e.href || e.dismissKey || e.fix?.button || e.guide}
										<div class="acts">
											{#if e.fix?.button}<a class="button line-button" href={e.fix.button.href}><Icon name={opens(e.fix.button.href)} />{e.fix.button.label}</a>{/if}
											{#if e.href}<a class={{ button: !e.external, 'line-button': !e.external }} href={e.href} target={e.external ? '_blank' : undefined} rel={e.external ? 'noopener noreferrer' : undefined}>{e.hrefText}{#if e.kind === 'proxy'}<span class="sr"> (choose a service)</span>{/if}</a>{/if}
											{#if e.guide}<a href={e.guide} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}<span class="sr">: {e.text.split(':')[0]}</span></a>{/if}
											{#if e.dismissKey}<button type="button" class="line-button" data-dismiss aria-label="Dismiss: {e.text}" onclick={() => dismissNotice(e)} aria-disabled={dismissBusy ? 'true' : undefined}>Dismiss</button>{/if}
										</div>
									{/if}
								{/if}
							</div>
							{#if !e.dismissKey}<button type="button" class="quiet hide" data-hide title="Hide until it changes" onclick={() => hide(e)}><Icon name="close" /><span class="sr">Hide until it changes: {e.service ? `${e.service.service}: ` : ''}{e.text}</span></button>{/if}
						</li>
					{/each}
				</ul>
			</Card>
		</div>
	{/if}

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
		<Card id="recent-deploys" title="Recent deploys" testid="recent-deploys">
			{#snippet actions()}<a class="tap" href="/projects">All projects</a>{/snippet}
			{#if !recent}
				<p class="note"><span aria-hidden="true">◌</span> Unknown: the recent deploys could not be read. Use Refresh to try again.</p>
			{:else if recent.length === 0}
				<Empty icon="up"><p>No deploys yet.</p></Empty>
			{:else}
				<RecentDeploys deploys={recent} now={Date.parse(loadedAt)} />
			{/if}
		</Card>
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
		grid-template-columns: 1.375rem minmax(0, 1fr) auto;
		align-items: center;
		padding: 0.375rem 0;
	}
	.alist .acts .button,
	.alist .acts button {
		gap: 0.4375rem;
		font-size: 0.8125rem;
		font-weight: 600;
	}
	/* What to do is at the end of the line, where there is room. */
	@media (min-width: 56.25rem) {
		.alist > li > div {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			gap: 0 0.25rem;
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
	/* The whole --target to press; the negative margin keeps the line no taller than it looks. */
	.quiet {
		min-height: var(--target);
		margin-block: -0.125rem;
		border-color: transparent;
		background: none;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 500;
	}
	.quiet:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	.fold,
	.hide {
		width: var(--target);
		padding: 0;
		justify-content: center;
	}
	.fold[aria-expanded='true'] :global(svg) {
		transform: rotate(180deg);
	}
	.alist > li:first-child {
		padding-top: 0;
	}
	.alist > li:last-child {
		padding-bottom: 0;
	}
	.fixnote {
		display: block;
		flex-basis: 100%;
		color: var(--muted);
	}
	.figures {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 0.75rem;
		margin: 0 0 0.875rem;
		padding: 0;
		list-style: none;
	}
	@media (min-width: 68.75rem) {
		.figures {
			grid-template-columns: repeat(auto-fit, minmax(0, 1fr));
			grid-auto-flow: column;
			grid-auto-columns: minmax(0, 1fr);
			grid-template-columns: none;
		}
	}
	.figures a {
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
		height: 100%;
		padding: 0.75rem min(1rem, 4vw);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		color: var(--text);
		text-decoration: none;
	}
	.figures a:hover {
		border-color: var(--field);
	}
	.cap,
	.line {
		display: flex;
		align-items: center;
		gap: 0.4375rem;
		min-width: 0;
		color: var(--muted);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.cap {
		font-weight: 600;
	}
	.cap :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.num {
		font-size: 1.75rem;
		font-weight: 700;
		line-height: 1.2;
	}
	.num.word {
		font-size: 1.25rem;
		color: var(--muted);
	}
	p {
		margin: 0 0 0.75rem;
	}
	/* A phone: 16 px above and below each line, the mark and "×" beside its first line, the buttons 12 px under the words. */
	@media (max-width: 56.24rem) {
		:global(.panel-body:has(> .alist)) {
			padding-block: 0;
		}
		.alist > li,
		.alist > li:first-child,
		.alist > li:last-child {
			align-items: start;
			padding: 1rem 0;
			line-height: 1.4;
		}
		.alist > li > :global(:first-child) {
			margin-top: 0.0625rem;
		}
		.alist .acts {
			gap: 0.5rem 0.75rem;
			margin-top: 0.75rem;
		}
		.hide {
			width: 2.75rem;
			min-height: 2.75rem;
			margin: -0.75rem -0.8125rem -0.75rem 0;
		}
	}
</style>
