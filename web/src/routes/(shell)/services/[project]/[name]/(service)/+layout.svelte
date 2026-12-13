<script lang="ts">
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import { afterNavigate, beforeNavigate } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import { bar } from '../../../../../../lib/bar.svelte';
	import Alerts from '../../../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import FormDialog from '../../../../../../lib/FormDialog.svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import PageHeading from '../../../../../../lib/PageHeading.svelte';
	import StateBadge from '../../../../../../lib/StateBadge.svelte';
	import { ApiError, runAction } from '../../../../../../lib/api';
	import { ServiceCtx, provideService, queuedMessage } from '../../../../../../lib/servicectx.svelte';
	import {
		SEC6_DOCS_URL,
		breakable,
		appAddress,
		healthText,
		mutationMessage,
		pendingText,
		repositoryOf,
		servicePath,
		sharesPanelText,
		strategyConsequence,
		strategyWord,
		type QueuedDeploy
	} from '../../../../../../lib/services';
	import { absolute } from '../../../../../../lib/time';
	import { METRICS_TEXT, getServer, refusalText, serverPath } from '../../../../../../lib/servers';
	import { COMPOSE_APPLIED_URL } from '../../../../../../lib/databases';
	import { cpu, execCommand, mem, psCommand, roleWord, safeName, uptime } from '../../../../../../lib/runtime';

	let { children } = $props();

	const ctx = new ServiceCtx();
	provideService(ctx);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	ctx.focusAlert = () => alerts?.focus();

	// Loaded when another service is opened and by Refresh; no polling. Moving between
	// Deploys and Settings keeps the same service, so it asks nothing.
	let loadedRef = '';
	$effect(() => {
		const p = page.params.project ?? '';
		const n = page.params.name ?? '';
		untrack(() => {
			if (`${p}/${n}` === loadedRef) return;
			loadedRef = `${p}/${n}`;
			ctx.project = p;
			ctx.name = n;
			ctx.service = undefined;
			ctx.runtime = undefined;
			ctx.runtimeFailed = false;
			copied = '';
			ctx.deploys = undefined;
			ctx.busy = false;
			ctx.generation++;
			ctx.clearMessages();
			void ctx.load(false);
		});
	});
	onDestroy(() => ctx.abort());

	// A dialog that is open when the page moves on (browser Back) is closed: it must not act on another service.
	beforeNavigate(() => {
		confirmDialog?.close();
		formDialog?.close();
	});
	// Moving between the sub-pages puts focus on the new section's heading (and #port on the port section).
	afterNavigate(async (nav) => {
		if (nav.type === 'enter' || !nav.to) return;
		const inGroup = (id: string | null | undefined) => !!id?.includes('(service)');
		const same = nav.from?.params?.project === nav.to.params?.project && nav.from?.params?.name === nav.to.params?.name;
		const wantPort = nav.to.url.hash === '#port' && inGroup(nav.to.route.id);
		if (!wantPort && !(same && inGroup(nav.from?.route.id) && inGroup(nav.to.route.id))) return;
		await tick();
		await tick();
		const target = wantPort ? document.getElementById('h-port') : document.querySelector<HTMLElement>('main [data-subpage]');
		target?.focus();
	});

	/** A tab focused by keyboard is brought fully into the scrolling tab strip, with room for its focus ring (R7). */
	function showTab(e: FocusEvent) {
		(e.target as HTMLElement).scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' });
	}

	const svc = $derived(ctx.service);
	const rt = $derived(ctx.runtime);
	const liveC = $derived(rt?.containers.find((c) => c.role === 'live'));
	const clock = (iso: string) => (Number.isNaN(Date.parse(iso)) ? 'unknown' : new Date(iso).toISOString().slice(11, 16) + ' UTC');
	const stamp = (iso: string) => (Number.isNaN(Date.parse(iso)) ? 'unknown' : absolute(iso));
	// Copy (plan 0020 D10): the status line says what happened; the text always stays selectable.
	let copied = $state('');
	let copyFailed = $state(false);
	let copyTimer: ReturnType<typeof setTimeout> | undefined;
	async function copy(text: string, what: string) {
		// Cleared first, so the same message twice is announced twice; gone after about 5 s (one timeout).
		clearTimeout(copyTimer);
		copied = '';
		copyFailed = false;
		await tick();
		try {
			await navigator.clipboard.writeText(text);
			copied = `Copied the ${what}.`;
		} catch {
			copyFailed = true;
			copied = 'Could not copy: select the text and copy it yourself.';
		}
		copyTimer = setTimeout(() => {
			copied = '';
			copyFailed = false;
		}, 5000);
	}
	onDestroy(() => clearTimeout(copyTimer));
	// The phone top bar names the service and shows its state (it is the page's context when the h1 has scrolled away).
	// Plan 0016 step 12; commit 59774ed dropped this effect by mistake, so the bar said only "ServerDock" on service pages.
	$effect(() => {
		bar.title = ctx.notFound ? '' : `${ctx.project}/${ctx.name}`;
		bar.state = ctx.notFound ? '' : (svc?.state ?? '');
		return () => {
			bar.title = '';
			bar.state = '';
		};
	});
	const live = $derived(ctx.live);
	const section = $derived(page.route.id?.endsWith('/settings') ? 'settings' : page.route.id?.endsWith('/environment') ? 'environment' : page.route.id?.endsWith('/domains') ? 'domains' : page.route.id?.endsWith('/builds') ? 'builds' : page.route.id?.endsWith('/logs') ? 'logs' : 'deploys');
	const sectionTitle = $derived(section === 'settings' ? 'Settings' : section === 'environment' ? 'Environment' : section === 'domains' ? 'Domains' : section === 'builds' ? 'Builds' : section === 'logs' ? 'Logs' : 'Deploys');
	const sec6 = $derived(svc?.warnings.find((w) => w.code === 'shares_panel_address'));
	const noLive = 'The service has no live version yet. Deploy it first.';
	// A service on another server: while its server is not connected, deploys and changes are refused. The reason is visible text.
	const remote = $derived(!!svc && !!svc.server && svc.server !== 'local');
	const refusal = $derived(remote && svc ? refusalText(svc.server, svc.server_status) : '');
	let lastSeen: string | undefined = $state();
	$effect(() => {
		const server = remote && refusal ? svc?.server : undefined;
		lastSeen = undefined;
		if (!server) return;
		const c = new AbortController();
		getServer(server, c.signal).then((d) => (lastSeen = d.last_seen_at), () => {});
		return () => c.abort();
	});
	const pending = $derived(pendingText(svc?.pending_changes));
	const forced = $derived(!!svc && svc.strategy !== 'stop_first' && (svc.volumes ?? []).some((m) => !m.read_only) && (svc.effective_strategy ?? 'stop_first') === 'stop_first');

	/** Runs one action: the label is spoken while it runs; the result is said only if this service is still the page. */
	async function act<T>(ref: string, label: string, fn: () => Promise<T>, done: (out: T) => string) {
		const end = ctx.begin(label);
		if (!end) return;
		try {
			const out = await fn();
			if (ctx.ref !== ref) return;
			await ctx.load(false);
			if (ctx.ref === ref) ctx.say(done(out));
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	/** A git service has no image to name: Deploy builds the branch's newest commit (builds.start) and deploys it when it succeeds. */
	async function buildAndDeploy() {
		if (!svc?.git || !ctx.idle()) return;
		const ref = ctx.ref;
		const cur = svc;
		const ok = await confirmDialog?.ask({
			title: `Build and deploy ${ref}?`,
			lines: [
				`Builds the newest commit of ${cur.git?.branch} from ${cur.git?.repo_url}, then deploys it when the build succeeds. The build runs in the background; its log is on the Builds tab.`,
				strategyConsequence(cur.strategy)
			],
			confirm: 'Build and deploy'
		});
		if (!ok || ctx.ref !== ref) return;
		const end = ctx.begin('Build request sent, waiting for the answer…');
		if (!end) return;
		try {
			const out = await runAction<{ build: number; status: string }>('builds.start', { service: ref });
			if (ctx.ref === ref) {
				await ctx.load(false);
				ctx.say(out.status === 'duplicate' ? `That commit was already built or queued: build #${out.build}. See the Builds tab.` : `Build #${out.build} queued. It builds, then deploys. See the Builds tab for its log.`);
			}
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	async function deploy() {
		if (svc?.git) return buildAndDeploy();
		if (!svc || !ctx.idle()) return;
		const ref = ctx.ref; // what the dialog was opened for, whatever the page shows later
		const cur = svc;
		const repo = repositoryOf(cur.image_ref);
		let closed = false;
		const asked = formDialog?.ask(
			{
				title: `Deploy ${ref}`,
				lines: [
					`Starts a new deploy of ${ref}. It pulls the image below again, so a moving tag such as latest may bring a newer version.`,
					`The repository stays ${repo}. Change only the tag or digest here; to use another repository, use Settings.`,
					strategyConsequence(cur.strategy)
				],
				label: 'Tag or digest',
				hint: `For example ${repo}:1.2 or ${repo}@sha256:…`,
				value: cur.image_ref,
				confirm: 'Deploy',
				invalid: 'Enter the image to deploy, with a tag or a digest.',
				working: 'Deploy request sent, waiting for the answer'
			},
			async (image) => {
				const end = ctx.begin('Deploy request sent, waiting for the answer…');
				if (!end) return 'Another action on this service is still running. Wait for it to finish, then try again.';
				try {
					const out = await runAction<QueuedDeploy>('services.deploy', { service: ref, ...(image !== cur.image_ref ? { image_ref: image } : {}) });
					if (ctx.ref === ref) {
						await ctx.load(false);
						ctx.say(queuedMessage('Deploy', out));
					}
					return undefined;
				} catch (e) {
					if (!(e instanceof ApiError) || e.status === 401) {
						if (ctx.ref === ref) await ctx.fail(e);
						return undefined;
					}
					const msg = mutationMessage(e);
					if (!closed) ctx.status = ''; // the dialog shows the refusal; the page must not keep saying "waiting"
					// With the dialog gone, the page's alert says it; with it open, it shows in the dialog and keeps the typed text.
					if (closed && ctx.ref === ref) await ctx.alert(`The deploy was not queued: ${msg}`);
					return msg;
				} finally {
					end();
				}
			}
		);
		void asked?.then(() => (closed = true));
	}

	async function redeploy() {
		if (!svc || !live || !ctx.idle()) return;
		const ref = ctx.ref;
		const cur = svc;
		const l = live;
		const ok = await confirmDialog?.ask({
			title: `Redeploy ${ref}?`,
			lines: [
				`Starts a new deploy that reuses the exact image of live deploy #${l.number} (${l.image_ref}) with its settings, in a fresh container. Nothing is pulled again.`,
				strategyConsequence(cur.strategy)
			],
			confirm: 'Redeploy'
		});
		if (ok && ctx.ref === ref) await act(ref, 'Redeploying…', () => runAction<QueuedDeploy>('services.redeploy', { service: ref }), (q) => queuedMessage('Redeploy', q));
	}

	async function restart() {
		if (!svc || !live || !ctx.idle()) return;
		const ref = ctx.ref;
		const ok = await confirmDialog?.ask({
			title: `Restart ${ref}?`,
			lines: [
				`The app is down while its container restarts: expect a short outage until the health check passes again. The address stays the same.`,
				'To switch to a fresh container without an outage, use Redeploy instead (blue-green services only).'
			],
			confirm: 'Restart now'
		});
		if (ok && ctx.ref === ref)
			await act(ref, 'Restarting…', () => runAction<{ status: string }>('services.restart', { service: ref }), () => `Restart queued. The app is briefly down while it restarts. It runs in the background: use Refresh to see how it goes.`);
	}
</script>

<svelte:head>
	<title>{ctx.notFound ? 'Service not found' : `${sectionTitle} · ${ctx.name} · ${ctx.project}`} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

{#if ctx.notFound}
	<PageHeading>Service not found</PageHeading>
	<p>There is no service called <code>{ctx.ref}</code>. It may have been deleted.</p>
	<p><a class="button" href="/services">Back to Services</a></p>
{:else}
	<nav aria-label="Breadcrumb">
		<ol class="crumbs" role="list">
			<li><a href="/services">Services</a></li>
			<li>{ctx.project}</li>
			<li><span aria-current="page">{ctx.name}</span></li>
		</ol>
	</nav>
	<div class="head">
		<div>
			<PageHeading>{ctx.name} {#if svc}<StateBadge state={svc.state} />{/if}</PageHeading>
			{#if svc}<p class="sub">{svc.git ? 'Git build' : 'Docker image'} · {strategyWord(svc.strategy)}{#if remote}{' · '}<span data-testid="on-server">on <a href={serverPath(svc.server)}>{svc.server}</a></span>{/if}</p>{/if}
		</div>
		<div class="actions">
			<button type="button" onclick={() => {
				if (ctx.loading) return;
				void ctx.load(true);
				ctx.extraRefresh?.();
			}} aria-disabled={ctx.loading ? 'true' : undefined}>Refresh</button>
			<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : restart())} aria-disabled={!svc || ctx.busy || !live || refusal ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : svc && !live ? 'no-live' : undefined}>Restart</button>
			<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : redeploy())} aria-disabled={!svc || ctx.busy || !live || refusal ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : svc && !live ? 'no-live' : undefined}>Redeploy</button>
			<button type="button" class="primary" onclick={() => (refusal ? ctx.alert(refusal) : deploy())} aria-disabled={!svc || ctx.busy || refusal ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : undefined}>Deploy</button>
		</div>
	</div>
	{#if svc && refusal}
		<div class="banner" data-testid="server-banner">
			<p id="server-refusal"><StatusIcon name={svc.server_status === 'instance_changed' ? 'error' : 'warn'} /> <span id="server-refusal-text">{refusal}</span> The state shown below is what ServerDock last knew{lastSeen ? `: ${svc.server} was last seen ${absolute(lastSeen)}` : ''}, not what is running now. <a href={serverPath(svc.server)}>See {svc.server}</a></p>
		</div>
	{/if}
	{#if svc && !live}<p id="no-live" class="hint">Redeploy and Restart need a live version. {noLive}</p>{/if}

	<Alerts error={ctx.error} links={ctx.links} status={ctx.status} bind:this={alerts} />

	{#if !svc}
		{#if ctx.loadError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load this service. Use Refresh to try again.</p>
		{:else}
			<p class="note">Loading the service…</p>
		{/if}
	{:else}
		{#if ctx.loadError}
			<!-- The last good service stays (the forms below keep what was typed) but its state is not shown as current. -->
			<p class="note" data-testid="status-unknown"><span aria-hidden="true">◌</span> Status unknown: could not load this service again. What is shown below may be out of date. Use Refresh to try again.</p>
		{/if}
		{#if !ctx.loadError}
		{#if svc.needs_attention === 'versions_kept'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> Two versions of this service may be running after an unfinished stop-first deploy. ServerDock settles this by itself; try again once the service has settled.</p></div>
		{:else if svc.needs_attention === 'previous_version_down'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="error" /> A stop-first deploy failed and the previous version did not come back. Deploy again or roll back to a version that was live.</p></div>
		{:else if svc.needs_attention === 'delete_confirm_again'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> A delete of this service needed a fresh confirmation and did not run. Nothing was deleted and the service was left as it was. Deploys and restarts that were queued were cancelled, and a deploy that was running was stopped or, if it had already switched, finished early. Open Settings and use Delete again.</p></div>
		{:else if svc.needs_attention === 'delete_interrupted'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> A delete of this service did not finish. Open Settings and delete it again to finish it.</p></div>
		{/if}

		<div class="row three">
			<Card landmark={false} id="c-running" title="Running now" testid="card-running">
				{#snippet actions()}{#if rt}<span class="when">read <time datetime={rt.sampled_at}>{clock(rt.sampled_at)}</time></span>{/if}{/snippet}
				{#if live}
					<div class="grp">
						<h3>Deploy</h3>
						<dl class="kv">
							<dt>Live</dt>
							<dd><strong>#{live.number}</strong> · <StateBadge state={svc.state} /><span class="sl">since {absolute(live.finished_at || live.created_at)}</span></dd>
							<dt>Image</dt>
							<dd><code>{#each breakable(live.image_ref ?? '') as part, i (i)}{part}<wbr />{/each}</code></dd>
							{#if live.repo_digest}<dt>Digest</dt><dd><code>{live.repo_digest}</code></dd>{/if}
						</dl>
					</div>
					<div class="grp">
						<h3>Health</h3>
						<dl class="kv">
							<dt>Up</dt>
							{#if liveC?.started_at}
								<dd><strong>{uptime(liveC.started_at, rt!.sampled_at)}</strong><span class="sl">since {clock(liveC.started_at)}</span></dd>
							{:else}
								<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">{ctx.runtimeFailed ? 'Docker could not be asked just now' : rt ? 'not read from Docker' : 'reading…'}</span></dd>
							{/if}
							<dt>Restarts</dt>
							{#if liveC?.restart_count !== undefined && liveC.restart_count !== null}
								<dd><strong>{liveC.restart_count}</strong><span class="sl">since this deploy's container was created</span></dd>
							{:else}
								<dd><span aria-hidden="true">◌</span> Unknown</dd>
							{/if}
						</dl>
					</div>
					<div class="grp">
						<h3>Usage</h3>
						{#if svc.metrics === 'not_available'}
							<p class="hint" data-testid="metrics-na"><span aria-hidden="true">◌</span> {METRICS_TEXT}</p>
						{:else}
						<dl class="kv">
							<dt>CPU</dt>
							{#if rt?.cpu_pct !== undefined && rt.cpu_pct !== null}
								<dd><strong>{cpu(rt.cpu_pct)}</strong><span class="sl">of one core</span></dd>
							{:else}
								<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">no sample in the last minute yet</span></dd>
							{/if}
							<dt>Memory</dt>
							{#if rt?.mem_bytes !== undefined && rt.mem_bytes !== null}
								<dd>
									<strong>{mem(rt.mem_bytes)}</strong>{#if rt.mem_limit_bytes}<span class="sl">/ {mem(rt.mem_limit_bytes)} limit</span>
										<meter class="bar" aria-hidden="true" min="0" max={rt.mem_limit_bytes} value={Math.min(rt.mem_bytes, rt.mem_limit_bytes)}></meter>{/if}
								</dd>
							{:else}
								<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">no sample in the last minute yet{rt?.mem_limit_bytes ? `. Limit ${mem(rt.mem_limit_bytes)}` : ''}</span></dd>
							{/if}
						</dl>
						{/if}
					</div>
					<div class="cardtext">
						{#if svc.state === 'missing'}
							<p class="warn" data-testid="state-missing"><span aria-hidden="true">◆</span> ServerDock cannot find the container of the live version. Redeploy to create it again.</p>
						{:else if svc.state === 'exited'}
							<p class="warn"><StatusIcon name="error" /> The live version has exited. Restart it, or Redeploy.</p>
						{:else if svc.state === 'restarting'}
							<p class="warn"><StatusIcon name="warn" /> The live version keeps restarting. Check its health settings, or roll back.</p>
						{:else if svc.state === 'unknown' && remote}
							<p class="warn"><span aria-hidden="true">◌</span> The state is not known until {svc.server} has been checked.{#if svc.last_known_state}{' '}It was last seen as {svc.last_known_state}{#if svc.state_age_s != null}, {Math.max(1, Math.round(svc.state_age_s / 60))} min ago{/if}.{/if}</p>
						{:else if svc.state === 'unknown'}
							<p class="warn"><span aria-hidden="true">◌</span> ServerDock cannot confirm the state with Docker right now. Use Refresh to ask again.</p>
						{/if}
					</div>
				{:else}
					<div class="cardtext">
						<p>Nothing is running: this service has no live version yet.</p>
						{#if svc.git}<p class="hint">Next deploy builds <code>{svc.git.branch}</code> from git.</p>{:else}<p class="hint">Next deploy uses <code>{svc.image_ref}</code>.</p>{/if}
					</div>
				{/if}
				{#if pending}<p class="hint" data-testid="pending-changes"><span aria-hidden="true">○</span> {pending}</p>{/if}
				{#if live}<p class="hint foot">History and charts: the Usage card on the Deploys tab.</p>{/if}
			</Card>

			<Card landmark={false} id="c-traffic" title="Traffic" testid="card-traffic">
				<dl class="kv">
					<dt>Address</dt>
					<dd>
						{#if svc.public_port}<code>{appAddress(svc.public_port)}</code><span class="sl">Plain HTTP, public port</span>{:else}Not exposed: the app has no public port{svc.container_port ? '' : ' and listens on no port'}.{/if}
					</dd>
					<dt>Health check</dt>
					<dd>{healthText(svc)}</dd>
					<dt>Strategy</dt>
					<dd data-testid="card-strategy"><strong>{strategyWord(svc.strategy)}</strong><span class="sl">{strategyConsequence(svc.strategy)}</span><span class="sl">Drain {svc.drain_s} s · stop grace {svc.stop_grace_s} s</span></dd>
				</dl>
				<div class="cardtext">
					{#if forced}<p class="hint" data-testid="strategy-forced"><span aria-hidden="true">◆</span> The next deploy runs stop-first: a writable mount forces it.</p>{/if}
					{#if svc.route_error}
						<p class="warn" data-testid="route-error"><StatusIcon name="error" /> Route problem: {svc.route_error} <a href="{servicePath(svc)}/settings#port">Open Settings to try again</a>.</p>
					{:else if svc.public_port && svc.routes_stale}
						<p class="warn"><StatusIcon name="warn" /> The proxy may not match the saved route. <a href="{servicePath(svc)}/settings#port">Open Settings to try again</a>.</p>
					{:else if svc.public_port && !svc.routes_ready}
						<p class="hint"><span aria-hidden="true">◌</span> Routes are not served yet: ServerDock is still reading the container list.</p>
					{/if}
					{#if sec6}
						<details class="why sec6" data-testid="sec6">
							<summary><StatusIcon name="warn" /> Shares the panel's address <span class="w">Why?<svg class="chev" viewBox="0 0 20 20" aria-hidden="true" focusable="false"><path d="M7 4l6 6-6 6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg></span></summary>
							<p>{sharesPanelText(sec6.message, svc.public_port ?? null)} <a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></p>
						</details>
					{/if}
				</div>
			</Card>

			<Card landmark={false} id="c-runtime" title="Runtime" testid="card-runtime">
				{#snippet actions()}{#if rt}<span class="when">from Docker, <time datetime={rt.sampled_at}>{clock(rt.sampled_at)}</time></span>{/if}{/snippet}
				{#if !live}
					<p class="hint"><span aria-hidden="true">◌</span> No running container to show: this service has no live version yet.</p>
				{:else if ctx.runtimeFailed}
					<p class="hint"><span aria-hidden="true">◌</span> Unknown: ServerDock could not read the containers from Docker just now. Use Refresh to try again.</p>
				{:else if !rt}
					<p class="hint">Reading the containers…</p>
				{:else}
					<ul class="ctrs" role="list">
						{#each rt.containers as c (c.name ?? c.role)}
							<li>
								<div class="top">
									{#if safeName(c.name)}
										<code>{c.name}</code>
										<button type="button" onclick={() => copy(c.name!, 'container name')}>Copy<span class="sr"> container name {c.name}</span></button>
									{:else}
										<span class="hint"><span aria-hidden="true">◌</span> Name not confirmed</span>
									{/if}
								</div>
								<span class="sl">{roleWord(c.role)} · <StateBadge state={c.state} />{#if c.started_at}{' · up '}{uptime(c.started_at, rt.sampled_at)}{/if}{#if c.restart_count !== undefined && c.restart_count !== null}{' · '}{c.restart_count} {c.restart_count === 1 ? 'restart' : 'restarts'}{/if}</span>
							</li>
						{/each}
					</ul>
					{#if rt.note}<p class="hint"><span aria-hidden="true">◌</span> {rt.note}</p>{/if}
					{#if psCommand(svc.project)}
					<div class="cmdbox">
						<p class="lbl">Every container of project {svc.project}</p>
						<div class="cmd"><code>{psCommand(svc.project)}</code><button type="button" onclick={() => copy(psCommand(svc.project), 'list command')}>Copy<span class="sr"> list command for project {svc.project}</span></button></div>
						<p class="sl">Matches names that start with sd-{svc.project}- (a project named {svc.project}-x would match too).</p>
					</div>
					{/if}
					<div class="cmdbox">
						<p class="lbl">Open a shell</p>
						{#if safeName(liveC?.name) && liveC?.state === 'running'}
							<div class="cmd"><code>{execCommand(liveC.name)}</code><button type="button" onclick={() => copy(execCommand(liveC.name!), 'shell command')}>Copy<span class="sr"> shell command</span></button></div>
							<p class="sl">Run it on the server after you connect with ssh (root or the docker group). It is not recorded in ServerDock's audit log, and the name changes with each deploy. If the image has no <code>sh</code>, try <code>bash</code>. A browser terminal is planned.</p>
						{:else}
							<p class="hint"><span aria-hidden="true">◌</span> No running container to open a shell in.</p>
						{/if}
					</div>
					<details class="compose"><summary>From a Compose file?</summary><p class="sl">ServerDock does not run <code>docker compose</code>. It reads the file and makes each Compose service a ServerDock service in project {svc.project}, with containers named <code>sd-{svc.project}-&lt;service&gt;-d&lt;deploy id&gt;-a&lt;try&gt;</code>. So <code>docker compose -p {svc.project} ps</code> finds nothing, and <code>docker compose up</code> by hand would start a second copy that ServerDock does not manage. <a href={COMPOSE_APPLIED_URL} target="_blank" rel="noopener noreferrer">How Compose files are applied (opens GitHub)</a></p></details>
					<p class="sr" role="status">{copyFailed ? '' : copied}</p>
					{#if copyFailed}<p class="sl" role="alert">{copied}</p>{:else if copied}<p class="sl" aria-hidden="true">{copied}</p>{/if}
				{/if}
			</Card>
		</div>

		{/if}

		<!-- svelte-ignore a11y_no_noninteractive_element_interactions (only keeps the focused tab inside the strip; the links are the controls) -->
		<nav aria-label="Service sections" class="tabs" onfocusin={showTab}>
			<ul role="list">
				<li><a href={servicePath(svc)} aria-current={section === 'deploys' ? 'page' : undefined}>Deploys</a></li>
				<li><a href="{servicePath(svc)}/logs" aria-current={section === 'logs' ? 'page' : undefined}>Logs</a></li>
				<li><a href="{servicePath(svc)}/environment" aria-current={section === 'environment' ? 'page' : undefined}>Environment</a></li>
				<li><a href="{servicePath(svc)}/domains" aria-current={section === 'domains' ? 'page' : undefined}>Domains</a></li>
				<li><a href="{servicePath(svc)}/builds" aria-current={section === 'builds' ? 'page' : undefined}>Builds</a></li>
				<li><a href="{servicePath(svc)}/settings" aria-current={section === 'settings' ? 'page' : undefined}>Settings</a></li>
			</ul>
		</nav>

		{@render children()}
	{/if}
{/if}

<style>
	.row.three :global(.panel) {
		display: flex;
		flex-direction: column;
	}
	.row.three :global(.panel-body) {
		flex: 1;
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}
	.foot {
		margin-top: auto;
	}
	.when {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.grp h3 {
		margin: 0 0 0.375rem;
		font-size: 0.78rem;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--muted);
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.bar {
		display: block;
		width: 100%;
		height: 0.5rem;
		margin-top: 0.25rem;
	}
	.why {
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		padding: 0 0.75rem;
	}
	.why summary {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.why .w {
		margin-left: auto;
		color: var(--muted);
		text-decoration: underline;
		text-underline-offset: 3px;
		font-weight: 500;
	}
	.why p {
		margin: 0 0 0.75rem;
	}
	.ctrs {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 0.625rem;
	}
	.top,
	.cmd {
		display: flex;
		gap: 0.5rem;
		align-items: center;
		justify-content: space-between;
	}
	.top code,
	.cmd code {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.lbl {
		margin: 0 0 0.25rem;
		font-weight: 600;
		font-size: 0.875rem;
	}
	.cmdbox {
		margin: 0;
	}
	.compose summary {
		min-height: var(--target);
		display: flex;
		align-items: center;
		font-weight: 600;
		font-size: 0.875rem;
	}
	.why .w {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
	}
	.chev {
		width: 1rem;
		height: 1rem;
	}
	details[open] .chev {
		transform: rotate(90deg);
	}
	/* The tab strip (plan 0016 D22, R7): its own horizontal scroller. The padding keeps the 3 px focus ring and
	   its 2 px offset inside the scroller's box; the negative margin keeps the rule aligned with the page. */
	.tabs {
		overflow-x: auto;
		padding-block: 6px;
		scroll-padding-inline: 6px; /* room for the focus ring when a tab is scrolled into view */
		margin: 0 0 0.75rem;
	}
	.tabs ul {
		display: flex;
		gap: 0.125rem;
		list-style: none;
		margin: 0;
		padding: 0 6px;
		width: max-content;
		min-width: 100%;
		border-bottom: 1px solid var(--line-2);
	}
	.tabs a {
		display: flex;
		align-items: center;
		min-height: var(--target);
		padding: 0.5rem 0.875rem;
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
		border-bottom: 2px solid transparent;
		margin-bottom: -1px;
	}
	.tabs a:hover {
		color: var(--text);
	}
	.tabs a[aria-current='page'] {
		color: var(--text);
		font-weight: 600;
		border-bottom-color: var(--text);
	}
	@media (forced-colors: active) {
		.tabs a {
			border-bottom-color: Canvas;
		}
		.tabs a[aria-current='page'] {
			border-bottom-color: CanvasText;
		}
	}
</style>
