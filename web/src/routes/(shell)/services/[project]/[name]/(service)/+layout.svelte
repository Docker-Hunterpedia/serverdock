<script lang="ts">
	import { reveal } from '../../../../../../lib/reveal';
	import Empty from '../../../../../../lib/Empty.svelte';
	import RefreshButton from '../../../../../../lib/RefreshButton.svelte';
	import NewerCommit from '../../../../../../lib/NewerCommit.svelte';
	import { deployLines } from '../../../../../../lib/pushcheck';
	import { builtHere, NO_BUILD } from '../../../../../../lib/versions';
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import { afterNavigate, beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import Icon, { type NavIcon } from '../../../../../../lib/Icon.svelte';
	import Alerts from '../../../../../../lib/Alerts.svelte';
	import GuideLink from '../../../../../../lib/GuideLink.svelte';
	import { docUrl } from '../../../../../../lib/site';
	import PowerDialog from '../../../../../../lib/PowerDialog.svelte';
	import { askLift, askLock } from '../../../../../../lib/lockask';
	import { ADMIN_LOCKED, LOCKED_REFUSAL, lockedSentence } from '../../../../../../lib/lock';
	import { ADMIN_STOPPED, alsoStarts, bare, canStart, canStop, powerEnd, stopWord, wantedStopped, stoppingText } from '../../../../../../lib/power';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import { screen } from '../../../../../../lib/screen.svelte';
	import MenuButton from '../../../../../../lib/MenuButton.svelte';
	import SideMenu from '../../../../../../lib/SideMenu.svelte';
	import { partsOf } from '../../../../../../lib/servicesettings';
	import EnvironmentSwitcher from '../../../../../../lib/EnvironmentSwitcher.svelte';
	import FormDialog from '../../../../../../lib/FormDialog.svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import PreviewLine from '../../../../../../lib/PreviewLine.svelte';
	import { previewNumber } from '../../../../../../lib/previews';
	import MoreMenu, { type MoreItem } from '../../../../../../lib/MoreMenu.svelte';
	import PageHeading from '../../../../../../lib/PageHeading.svelte';
	import StateBadge from '../../../../../../lib/StateBadge.svelte';
	import RestoreHold from '../../../../../../lib/RestoreHold.svelte';
	import { partlyBack, summary } from '../../../../../../lib/processes';
	import { ApiError, changedSince, runAction } from '../../../../../../lib/api';
	import { projectPath } from '../../../../../../lib/nav';
	import { ServiceCtx, provideService, queuedMessage } from '../../../../../../lib/servicectx.svelte';
	import { memoryWarnings, DATABASE_OPEN, DATABASE_UNCHECKED, SEC6_DOCS_URL, breakable, isKept, appAddress, healthText, mutationMessage, notDone, pendingText, repositoryOf, servicePath, stateInfo, sharesPanelText, strategyConsequence, strategyWord, type QueuedDeploy, type Service, deployStatusInfo } from '../../../../../../lib/services';
	import { absolute, relative } from '../../../../../../lib/time';
	import { METRICS_TEXT, getServer, refusalText, serverPath } from '../../../../../../lib/servers';
	import { FOLDER_REASON, can, isAdmin, usesServerFolder } from '../../../../../../lib/me.svelte';
	import { COMPOSE_APPLIED_URL } from '../../../../../../lib/databases';
	import { cpu, execCommand, mem, psCommand, roleWord, safeName, uptime } from '../../../../../../lib/runtime';

	let { children } = $props();

	const ctx = new ServiceCtx();
	provideService(ctx);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let restoreHold: RestoreHold | undefined = $state();
	ctx.focusAlert = () => alerts?.focus();
	ctx.redeploy = () => void redeploy();
	let power: PowerDialog | undefined = $state();
	ctx.stop = () => void (svc && power?.stop(svc));
	ctx.start = () => void (svc && power?.start(svc));
	ctx.askLock = () => void locking();
	async function locking() {
		const ref = ctx.ref;
		if (!svc) return;
		try {
			const said = await (svc.lock ? askLift(confirmDialog, svc) : askLock(formDialog, svc));
			if (said === undefined || ctx.ref !== ref) return;
			await ctx.load(false);
			if (ctx.ref !== ref) return;
			ctx.say(said);
			// The button that was used is gone or has moved: focus goes to what says the outcome.
			await tick();
			if (ctx.ref === ref) alerts?.focusStatus();
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		}
	}
	async function powerQueued(message: string, ref: string) {
		if (ctx.ref !== ref) return;
		const before = ctx.service?.state;
		await ctx.load(false);
		if (ctx.ref !== ref) return;
		// Only what the server says is under way is followed; what has ended already is said as it
		// is. A state that has not changed since before the question says nothing about its end.
		const s = ctx.service;
		const end = s && s.state !== before ? powerEnd(s, stateInfo(s.state).word) : undefined;
		ctx.say(end?.text ?? message);
		if (s && !end) ctx.follow({ power: true });
		// The button that was used may be gone: focus goes to what says the outcome.
		await tick();
		if (ctx.ref === ref) alerts?.focusStatus();
	}
	// Loaded when another service is opened and by Refresh; it asks again by itself only to follow a deploy or a
	// restart (servicectx). Moving between Deploys and Settings keeps the same service, so it asks nothing.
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
			ctx.restartQueued = false;
			ctx.stopFollow();
			ctx.runtime = undefined;
			ctx.runtimeFailed = false;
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
		restoreHold?.close();
		power?.close();
	});
	// Moving between the sub-pages puts focus on the new section's heading (and #port on the port section).
	afterNavigate(async (nav) => {
		if (nav.type === 'enter' || !nav.to) return;
		const inGroup = (id: string | null | undefined) => !!id?.includes('(service)');
		const same = nav.from?.params?.project === nav.to.params?.project && nav.from?.params?.name === nav.to.params?.name;
		// A link to a setting (#port, #part-storage) lands on it. A section that loads with the page focuses it itself.
		const hash = inGroup(nav.to.route.id) ? nav.to.url.hash.slice(1) : '';
		if (!hash && !(same && inGroup(nav.from?.route.id) && inGroup(nav.to.route.id))) return;
		await tick();
		await tick();
		const at = hash ? document.getElementById(hash === 'port' ? 'h-port' : hash) : null;
		const target = hash ? (at?.matches('[data-part]') ? at.querySelector<HTMLElement>('h2') : at) : document.querySelector<HTMLElement>('main [data-subpage]');
		if (target) target.tabIndex = -1;
		target?.focus();
	});

	/** A tab focused by keyboard is brought fully into the scrolling tab strip, with room for its focus ring (R7). */
	function showTab(e: FocusEvent) {
		(e.target as HTMLElement).scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' });
	}

	const svc = $derived(ctx.service);
	// Plain values, so that a service read again does not make the preview's line read its own again.
	const previewBase = $derived(svc?.environment_of);
	const previewNo = $derived(previewNumber(svc?.environment));
	const live = $derived(ctx.live);
	// Moved to another server (plan 0046): nothing is deployed or restarted here.
	const moved = $derived(svc?.state === 'moved');
	async function heldDone(message: string) {
		await ctx.load(false);
		ctx.say(message);
		await tick();
		alerts?.focusStatus();
	}
	const pending = $derived(pendingText(svc?.pending_changes));
	// One list for the tabs, the title and the current mark: the last part of the route id names the section.
	const SECTIONS = [
		['', 'General'],
		['deploys', 'Deploys'],
		['builds', 'Builds'],
		['logs', 'Logs'],
		['requests', 'Monitoring'],
		['terminal', 'Terminal'],
		['environment', 'Environment'],
		['domains', 'Domains'],
		['protection', 'Protection'],
		['settings', 'Settings'],
		['jobs', 'Jobs']
	];
	// One row of tabs, each a page with its own address. Terminal is a button of the page and Settings is reached from General.
	const TABS: Record<string, NavIcon> = { '': 'info', domains: 'globe', deploys: 'up', builds: 'wrench', logs: 'list', requests: 'chart', environment: 'code', protection: 'shield', jobs: 'clock' };
	// An app that is only kept has its history and Delete; the other tabs are not there.
	const KEPT_TABS = ['', 'deploys', 'settings'];
	// Settings and the terminal hold nothing a member may use.
	// A static site has no output to follow; only one built from an image can have commands around a deploy.
	// The list stands beside the page only where the container has room for both (the same 35rem as the styles).
	let splitWidth = $state(0);
	const beside = $derived(screen.wide && splitWidth >= 35 * parseFloat(getComputedStyle(document.documentElement).fontSize));
	const sections = $derived(SECTIONS.filter(([key]) => (!kept || KEPT_TABS.includes(key)) && ((key !== 'settings' && key !== 'terminal') || isAdmin()) && !(svc?.static && (key === 'logs' || key === 'terminal' || (key === 'jobs' && !svc.static.dir.startsWith('/'))))));
	const sectionHref = (key: string) => (svc ? servicePath(svc) : '') + (key && `/${key}`);
	const tabs = $derived(Object.keys(TABS).flatMap((k) => sections.filter(([key]) => key === k)));
	/** Refresh stands beside the other buttons while something on the page could not be read or is no longer followed. */
	const refreshShown = $derived(!svc || !!ctx.loadError || ctx.runtimeFailed || ctx.followStopped || svc.state === 'unknown');
	function refresh() {
		if (ctx.loading) return;
		void ctx.load(true);
		ctx.extraRefresh?.();
	}
	// What is done less often, behind the "⋯" button.
	const more = $derived.by(() => {
		if (!svc) return [];
		// Redeploy and Refresh are in here, unless the state of the page needs one of them beside the other buttons.
		const often: MoreItem[] = [];
		// A phone has one button beside the "⋯": Restart and Stop are in it.
		if (!screen.wide && !svc.static && !ctx.noStart && !wantedStopped(svc)) often.push({ label: 'Restart', icon: 'restart', onpick: () => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : restart()), off: ctx.busy || !live || !!refusal, why: refusal ? 'server-refusal-text' : !live ? 'no-live' : undefined });
		if (!screen.wide && !ctx.noStart && canStop(svc, isAdmin())) often.push({ label: stopWord(svc), icon: 'stop', onpick: () => (refusal ? ctx.alert(refusal) : ctx.stop?.()), off: ctx.busy || !!refusal, why: refusal ? 'server-refusal-text' : undefined });
		if (!ctx.noStart && !folder) often.push({ label: 'Redeploy', icon: 'restart', onpick: () => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : redeploy()), off: ctx.busy || !live || !!refusal || !!locked, why: refusal ? 'server-refusal-text' : locked ? 'lock-text' : !live ? 'no-live' : undefined });
		if (!refreshShown) often.push({ label: 'Refresh', icon: 'refresh', onpick: refresh, off: ctx.loading });
		const lockEntry: MoreItem[] = !kept && !svc.lock && can('services.lock_deploys') ? [{ label: 'Lock deploys…', icon: 'lock', onpick: () => ctx.askLock?.() }] : [];
		if (!isAdmin()) return [...often, ...lockEntry];
		const has = (k: string) => sections.some(([key]) => key === k);
		const out: MoreItem[] = [...often];
		if (!screen.wide && isAdmin() && !svc.static && !kept) out.unshift({ href: sectionHref('terminal'), label: 'Terminal', icon: 'terminal' });
		if (svc.database) out.push({ href: `/databases/${ctx.ref}`, label: 'Database page', icon: 'databases' });
		if (has('jobs')) out.push({ href: sectionHref('jobs'), label: 'Jobs and commands', icon: 'list' });
		if (!kept && !svc.database) out.push({ href: sectionHref('move'), label: 'Move to another server', icon: 'refresh' });
		out.push(...lockEntry);
		out.push({ href: `${sectionHref('')}#part-delete`, label: 'Delete service', icon: 'archive', danger: true });
		return out;
	});
	/** A member beside a folder of the server: only Redeploy and Restart (plan 0039). */
	const folder = $derived(!isAdmin() && usesServerFolder(svc));
	const section = $derived(page.route.id?.split('/(service)')[1]?.slice(1) ?? '');
	const kept = $derived(isKept(svc));
	/** The General page lists its settings beside it; an administrator only, and not for an app that is only kept. */
	const setItems = $derived(section === '' && isAdmin() && svc && !kept ? partsOf(svc).map((p) => ({ ...p, href: `${sectionHref('')}#part-${p.id}` })) : undefined);
	const sectionTitle = $derived(SECTIONS.find(([k]) => k === section)?.[1] ?? 'General');
	const goneHere = $derived(kept && !KEPT_TABS.includes(section));
	$effect(() => {
		if (goneHere && svc) void goto(servicePath(svc), { replace: true, state: { gone: sectionTitle } });
	});
	/** The name of the page that was asked for and is not there. */
	const gone = $derived(!section && kept ? (page.state as { gone?: string }).gone : undefined);
	let goneNote: HTMLElement | undefined = $state();
	$effect(() => {
		if (gone) void tick().then(() => goneNote?.focus());
	});
	const JOB_WORDS: Record<string, string> = { backup_scheduled: 'the backup', backup: 'the backup', volume_backup: 'the backup', volume_backup_scheduled: 'the backup', deploy: 'the deploy', build: 'the build', restart: 'the restart' };
	const jobWords = (kind: string) => JOB_WORDS[kind] ?? 'other work of this service';
	const noLive = 'The service has no live version yet. Deploy it first.';
	// A locked service (plan 0074): Deploy and Redeploy stay where they are, unavailable, with the banner read as their reason.
	const locked = $derived(kept ? undefined : (svc?.lock ?? undefined));
	// A member lifts a member's lock only.
	const mayLift = $derived(isAdmin() || !locked?.by_admin);
	// A service on another server: while its server is not connected, deploys and changes are refused. The reason is visible text.
	const remote = $derived(!!svc && !!svc.server && svc.server !== 'local');
	const refusal = $derived(remote && svc ? refusalText(svc.server, svc.server_status) : '');
	let lastSeen: string | undefined = $state();
	$effect(() => {
		const server = remote && refusal && isAdmin() ? svc?.server : undefined;
		lastSeen = undefined;
		if (!server) return;
		const c = new AbortController();
		getServer(server, c.signal).then((d) => (lastSeen = d.last_seen_at), () => {});
		return () => c.abort();
	});

	const consequence = (s: Service) => (s.static ? 'The old files keep being served until the new ones are ready.' : strategyConsequence(s.effective_strategy ?? s.strategy));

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

	/** The button that was used may be gone (the line about a newer commit): focus goes to what says the outcome. */
	async function keepFocus(ref: string) {
		await tick();
		if (ctx.ref === ref && document.activeElement === document.body) alerts?.focusStatus();
	}

	/** A git service has no image to name: Deploy builds the branch's newest commit (builds.start) and deploys it when it succeeds. */
	async function buildAndDeploy() {
		if (!svc?.git || !ctx.idle()) return;
		if (svc.lock) return ctx.alert(LOCKED_REFUSAL);
		const ref = ctx.ref;
		// Read again when the question opens: what was last found about the branch stands in it.
		const read = ctx.begin('Reading the service…');
		if (!read) return;
		await ctx.load(false);
		read();
		if (ctx.ref !== ref || !svc?.git || !ctx.idle()) return;
		ctx.status = '';
		const cur = svc;
		const found = cur.push_check ? deployLines(cur.push_check) : [];
		const ok = await confirmDialog?.ask({
			title: `Build and deploy ${ref}?`,
			lines: [
				`Builds the newest commit of ${cur.git?.branch} from ${cur.git?.repo_url}, then deploys it when the build succeeds. The build runs in the background; its log is on the Builds tab.`,
				...found,
				consequence(cur),
				...alsoStarts(cur)
			],
			warnings: memoryWarnings(cur),
			confirm: 'Build and deploy'
		});
		if (ctx.ref !== ref) return;
		if (!ok) return keepFocus(ref);
		const end = ctx.begin('Build request sent, waiting for the answer…');
		if (!end) return;
		try {
			const out = await runAction<{ build: number; status: string }>('builds.start', { service: ref });
			if (ctx.ref === ref) {
				await ctx.load(false);
				ctx.say(out.status === 'duplicate' ? `That commit was already built or queued: build #${out.build}. See the Builds tab.` : `Build #${out.build} queued. It builds, then deploys. See the Builds tab for its log.`);
				await keepFocus(ref);
			}
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	/** An app built here from an uploaded folder has no tag to choose and nothing to pull: Deploy runs the newest upload's image again. */
	async function deployUpload() {
		if (!svc || !ctx.idle()) return;
		if (svc.image_ref === NO_BUILD) return ctx.say("Nothing to deploy: no upload has built yet. Run serverdock up in the app's folder.");
		const ref = ctx.ref;
		const ok = await confirmDialog?.ask({
			title: `Deploy ${ref}?`,
			lines: [`Runs the image of the newest upload that built. Nothing is pulled. To deploy new code, run serverdock up again in the app's folder.`, strategyConsequence(svc.effective_strategy ?? svc.strategy), ...alsoStarts(svc)],
			warnings: memoryWarnings(svc),
			confirm: 'Deploy'
		});
		if (!ok || ctx.ref !== ref) return;
		const end = ctx.begin('Deploy request sent, waiting for the answer…');
		if (!end) return;
		try {
			const out = await runAction<QueuedDeploy>('services.deploy', { service: ref });
			if (ctx.ref === ref) {
				await ctx.load(false);
				ctx.say(queuedMessage('Deploy', out));
				ctx.follow({ deploy: out.deploy });
			}
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	async function deploy() {
		if (svc?.lock) return ctx.alert(LOCKED_REFUSAL);
		if (svc?.git) return buildAndDeploy();
		if (builtHere(svc?.image_ref)) return deployUpload();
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
					consequence(cur),
					...alsoStarts(cur)
				],
				warnings: memoryWarnings(cur),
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
						ctx.follow({ deploy: out.deploy });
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
					if (closed && ctx.ref === ref) await ctx.alert(notDone('The deploy was not queued: ', e));
					return msg;
				} finally {
					end();
				}
			}
		);
		void asked?.then(() => (closed = true));
	}

	async function redeploy(why?: string) {
		if (!svc || !live || !ctx.idle()) return;
		if (svc.lock) return ctx.alert(LOCKED_REFUSAL);
		const ref = ctx.ref;
		const cur = svc;
		const l = live;
		const ok = await confirmDialog?.ask({
			title: `Redeploy ${ref}?`,
			lines: [
				...(why ? [why] : []),
				`Starts a new deploy that reuses the exact image of live deploy #${l.number} (${l.image_ref}) with its settings${cur.static ? '' : ', in a fresh container'}. Nothing is pulled again.`,
				consequence(cur),
				...alsoStarts(cur)
			],
			warnings: memoryWarnings(cur),
			confirm: 'Redeploy'
		});
		if (!ok || ctx.ref !== ref) return;
		let stale = '';
		const send = () =>
			runAction<QueuedDeploy>('services.redeploy', { service: ref, deploy: l.number }).catch((e) => {
				stale = changedSince(e);
				throw e;
			});
		await act(ref, 'Redeploying…', send, (q) => {
			ctx.follow({ deploy: q.deploy });
			return queuedMessage('Redeploy', q);
		});
		if (!stale || ctx.ref !== ref) return;
		await ctx.load(false);
		if (ctx.ref === ref) await redeploy(stale);
	}

	async function restart() {
		if (!svc || !live || !ctx.idle()) return;
		const ref = ctx.ref;
		const list = svc.instances;
		const estimate = svc.restart_estimate_s;
		const spare = !!list && summary(list).webCopies > 1;
		const ok = await confirmDialog?.ask({
			title: `Restart ${ref}?`,
			lines: list?.length
				? [
						`Restarts one container at a time${estimate ? `, about ${estimate} seconds` : ''}. Takes longer with several copies: each one finishes its requests first.`,
						spare
							? 'Visitors are served by the other copies meanwhile. Other apps that call this one by its service name can still reach a copy that is restarting.'
							: 'There is one copy of web, so the app is down while that one restarts. The address stays the same.'
					]
				: [
						`The app is down while its container restarts: expect a short outage until the health check passes again. The address stays the same.`,
						'To switch to a fresh container without an outage, use Redeploy instead (blue-green services only).'
					],
			confirm: 'Restart now'
		});
		if (ok && ctx.ref === ref)
			await act(ref, 'Restarting…', async () => {
				const out = await runAction<{ status: string }>('services.restart', { service: ref });
				ctx.restartQueued = true;
				return out;
			}, () => {
				ctx.follow({ restart: true });
				return `Restart queued. ${list?.length ? 'The containers restart one at a time.' : 'The app is briefly down while it restarts.'} It runs in the background, and this page follows it.`;
			});
	}
</script>

<svelte:head>
	<title>{ctx.notFound ? 'Service not found' : `${sectionTitle} · ${ctx.name} · ${ctx.project}`} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirmDialog} />
<PowerDialog bind:this={power} queued={powerQueued} failed={(e) => ctx.fail(e)} begin={(label) => ctx.begin(label)} say={(message) => ctx.say(message)} />
<FormDialog bind:this={formDialog} />

{#if ctx.notFound}
	<Empty>
		<PageHeading>Service not found</PageHeading>
		<p>There is no service called <code>{ctx.ref}</code>. It may have been deleted.</p>
		<p><a class="button" href="/services">Back to Services</a></p>
	</Empty>
{:else}
	<nav aria-label="Breadcrumb">
		<ol class="crumbs onbar" role="list">
			<li><a href="/projects">Projects</a></li>
			<li><a href={projectPath(ctx.project)}>{ctx.project}{#if svc?.environment_of}{' '}({svc.environment} of {svc.environment_of}){/if}</a></li>
			<li><span aria-current="page">{ctx.name}</span></li>
		</ol>
	</nav>
	<div class="head app-head">
		<div class="who">
			{#if svc}<span class="sq" aria-hidden="true"><Icon name={svc.database ? 'databases' : svc.static ? 'globe' : 'services'} /></span>{/if}
		<div>
			<PageHeading>{ctx.name} {#if svc}<StateBadge state={svc.state} instances={svc.instances} />{/if}</PageHeading>
			<div class="subline">
				{#if svc}<p class="sub">{svc.git ? 'Git build' : builtHere(svc.image_ref) ? 'Built from an upload' : 'Docker image'} · {svc.static ? 'Static site' : strategyWord(svc.effective_strategy ?? svc.strategy)}{#if remote}{' · '}<span data-testid="on-server">on {#if isAdmin()}<a href={serverPath(svc.server)}>{svc.server}</a>{:else}{svc.server}{/if}</span>{/if}</p>{/if}
			{#if svc?.last_deploy}
				{const at = $derived(svc.last_deploy.finished_at ?? svc.last_deploy.created_at)}
				<p class="sub lastdeploy">Deploy #{svc.last_deploy.number}, {svc.last_deploy.status === 'running' ? 'deploying' : deployStatusInfo(svc.last_deploy.status).word.toLowerCase()}, <time datetime={at} title={absolute(at)}>{relative(at, Date.now())}</time></p>
			{/if}
			{#if svc && !previewNo && !screen.wide}<EnvironmentSwitcher project={ctx.project} app={ctx.name} current={svc.environment ?? ''} />{/if}
			</div>
		</div>
		</div>
		<div class="actions">
			{#if !folder && !ctx.noStart}
				<button type="button" class="primary" onclick={() => (refusal ? ctx.alert(refusal) : deploy())} aria-disabled={!svc || ctx.busy || refusal || locked ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : locked ? 'lock-text' : undefined}><Icon name="up" />Deploy</button>
			{:else if folder && !ctx.noStart}
				<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : redeploy())} aria-disabled={!svc || ctx.busy || !live || refusal || locked ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : locked ? 'lock-text' : svc && !live ? 'no-live' : undefined}><Icon name="restart" />Redeploy</button>
			{/if}
			{#if svc && !ctx.noStart && canStart(svc, isAdmin())}
				{const refused = $derived(!isAdmin() && !!svc.stop?.by_admin)}
				<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : refused ? ctx.alert(ADMIN_STOPPED) : ctx.start?.())} aria-disabled={ctx.busy || refusal || refused ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : refused ? 'admin-stopped' : undefined}><Icon name="play" />Start</button>
			{/if}
			{#if !svc?.static && !ctx.noStart && !wantedStopped(svc) && screen.wide}
				<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : !live ? ctx.alert(noLive) : restart())} aria-disabled={!svc || ctx.busy || !live || refusal ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : svc && !live ? 'no-live' : undefined}><Icon name="restart" />Restart</button>
			{/if}
			{#if svc && !ctx.noStart && canStop(svc, isAdmin()) && screen.wide}
				<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : ctx.stop?.())} aria-disabled={ctx.busy || refusal ? 'true' : undefined} aria-describedby={refusal ? 'server-refusal-text' : undefined}><Icon name="stop" />{stopWord(svc)}</button>
			{/if}
			{#if isAdmin() && svc && !svc.static && !kept && screen.wide}
				<a class="button" href={sectionHref('terminal')}><Icon name="terminal" />Terminal</a>
			{/if}
			{#if refreshShown}<RefreshButton onclick={refresh} busy={ctx.loading} />{/if}
			<MoreMenu label="More for {ctx.ref}" items={more} />
		</div>
	</div>
	{#if previewBase && previewNo}
		<PreviewLine base={previewBase} number={previewNo} project={ctx.project} />
	{/if}
	{#if svc && refusal}
		<div class="banner" data-testid="server-banner">
			<p id="server-refusal"><StatusIcon name={svc.server_status === 'instance_changed' ? 'error' : 'warn'} /> <span id="server-refusal-text">{refusal}</span> The state shown below is what ServerDock last knew{lastSeen ? `: ${svc.server} was last seen ${absolute(lastSeen)}` : ''}, not what is running now.{#if isAdmin()}{' '}<a href={serverPath(svc.server)}>See {svc.server}</a>{/if}</p>
		</div>
	{/if}
	{#if locked}
		<div class="banner locked" data-testid="locked">
			<p><Icon name="lock" /> <span id="lock-text"><strong>Locked</strong>{lockedSentence(locked)}{#if !mayLift}{' '}{ADMIN_LOCKED}{/if}</span>
			</p>
			<div class="actions">
				{#if mayLift && can('services.unlock_deploys')}<button type="button" onclick={() => ctx.askLock?.()} aria-disabled={ctx.busy ? 'true' : undefined}>Lift the lock</button>{/if}
				<GuideLink href={docUrl('guides/deploy-lock/')} about="the deploy lock" />
			</div>
		</div>
	{/if}
	{#if folder}<p class="hint" data-testid="folder-reason">{FOLDER_REASON}</p>{/if}
	{#if moved}<p class="banner" data-testid="moved"><StatusIcon name="info" /> This app was moved to another server, so it cannot be deployed or restarted here. {remote ? svc?.server : 'This server'} keeps its data, variables and files.</p>{/if}
	{#if svc && wantedStopped(svc)}
		<p class="banner" data-testid="stopped"><StatusIcon name="info" />
			{#if svc.state === 'stopping'}<span data-testid="stopping">{stoppingText(svc, ctx.stale, jobWords)}</span>
			{:else if svc.state === 'stop_failed'}Failed to stop{svc.stop?.reason ? `: ${bare(svc.stop.reason)}` : ''}. The app still runs.
			{:else if svc.state === 'starting'}A deploy is under way. It starts the service when it succeeds.
			{:else if svc.state === 'unknown'}Status unknown (last known: stopped).
			{:else}This service is stopped.{#if svc.domains?.length}{' '}Its addresses answer “This service is stopped”.{/if}{/if}
			{#if !isAdmin() && svc.stop?.by_admin}<span id="admin-stopped">{' '}{ADMIN_STOPPED}</span>{/if}
			{' '}<GuideLink href={docUrl('guides/stop-and-start/')} about="stopping and starting" />
		</p>
	{:else if svc?.state === 'start_failed'}
		<p class="banner" data-testid="start-failed"><StatusIcon name="error" /> Failed to start{svc.stop?.reason ? `: ${bare(svc.stop.reason)}` : ''}. Press Start to try again.</p>
	{/if}
	{#if svc?.move_left}<p class="banner" data-testid="move-left"><StatusIcon name="info" /> This app is {svc.move_left}.</p>{/if}
	{#if svc && !live && !ctx.noStart}<p id="no-live" class="hint">{svc.static ? 'Redeploy needs' : 'Redeploy and Restart need'} a live version. {noLive}</p>{/if}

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
		{#if svc.restore_held}<RestoreHold bind:this={restoreHold} refs={[svc.service]} done={heldDone} failed={(e) => ctx.fail(e)} />{/if}
		{#if svc.restore_held && svc.move_id && isAdmin()}<p><a href="/moves/{svc.move_id}">See the move of this app</a></p>{/if}
		{#if svc.database_open}
			<div class="banner" data-testid="database-open"><p><StatusIcon name="error" /> <strong>Urgent:</strong> {DATABASE_OPEN}</p></div>
		{:else if svc.database_unchecked}
			<div class="banner" data-testid="database-unchecked"><p><StatusIcon name="warn" /> {DATABASE_UNCHECKED}</p></div>
		{/if}
		{#if svc.refused_push}
			<div class="banner" data-testid="refused-push"><p><StatusIcon name="warn" /> A push from {absolute(svc.refused_push.at)} was not deployed{#if svc.refused_push.commit}{' '}(commit <code>{svc.refused_push.commit.slice(0, 7)}</code>){/if}{#if svc.refused_push.reason === 'held'}{' '}because the app was waiting after a restore of the server{:else if svc.refused_push.reason === 'stopped'}{' '}because the service was stopped{:else if svc.refused_push.reason === 'moved'}{' '}because the app was being moved{:else if svc.refused_push.reason === 'locked'}{' '}because the service {locked ? 'is' : 'was'} locked{/if}.{#if String(svc.state) !== 'moved'}{#if !svc.git}{' '}{locked ? 'Lift the lock, then run the CI job again to deploy it.' : svc.refused_push.reason === 'stopped' && wantedStopped(svc) ? 'Start the service, then run the CI job again to deploy it.' : svc.refused_push.reason === 'held' ? 'Redeploy the app first if it still waits, then run the CI job again to deploy it.' : 'Run the CI job again to deploy it.'}{:else if !folder}{' '}<button type="button" onclick={() => (refusal ? ctx.alert(refusal) : deploy())} aria-disabled={ctx.busy || refusal || locked ? 'true' : undefined} aria-describedby={locked ? 'lock-text' : undefined}>Deploy<span class="sr"> what was pushed</span></button>{/if}{/if}</p></div>
		{/if}
		{#if svc.push_check && String(svc.state) !== 'moved'}
			<NewerCommit check={svc.push_check} busy={ctx.busy} blocked={locked ? 'lock-text' : undefined} deploy={folder || ctx.noStart ? undefined : () => (refusal ? ctx.alert(refusal) : deploy())} />
		{/if}
		{#if svc.needs_attention === 'site_files_missing'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="error" /> The site’s files are missing. ServerDock tries to publish them again by itself. {#if !ctx.noStart}<button type="button" onclick={() => ctx.redeploy?.()} aria-disabled={ctx.busy ? 'true' : undefined}>Redeploy the site</button>{/if}</p></div>
		{/if}
		{#if svc.restart}
			<p class="banner" data-testid="restart-progress"><StatusIcon name="info" /> Restarting one container at a time: container {svc.restart.container} of {svc.restart.of}.{ctx.followStopped ? ' Use Refresh to see how far it is.' : ''}</p>
		{/if}
		{#if svc.needs_attention === 'versions_kept'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> A deploy or an upgrade was left unfinished: two versions may be running, or a database helper could not be removed. ServerDock settles this by itself; try again once the service has settled.</p></div>
		{:else if svc.needs_attention === 'previous_version_down'}
			{const partly = $derived(partlyBack(svc.instances))}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name={partly ? 'warn' : 'error'} /> {partly ?? 'A stop-first deploy failed and the previous version did not come back. Deploy again or roll back to a version that was live.'}</p></div>
		{:else if svc.needs_attention === 'delete_confirm_again'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> A delete of this service did not run: the sign-in that queued it had ended. Nothing was deleted and the service was left as it was. Deploys and restarts that were queued were cancelled, and a deploy that was running was stopped or, if it had already switched, finished early. {isAdmin() ? 'Use Delete again in the Danger zone below.' : 'An administrator has to delete it again.'}</p></div>
		{:else if svc.needs_attention === 'delete_interrupted'}
			<div class="banner" data-testid="needs-attention"><p><StatusIcon name="warn" /> A delete of this service did not finish. {isAdmin() ? 'Delete it again in the Danger zone to finish it.' : 'An administrator has to delete it again to finish it.'}</p></div>
		{/if}

		{/if}

		<!-- svelte-ignore a11y_no_noninteractive_element_interactions (only keeps the focused tab inside the strip; the links are the controls) -->
		<nav aria-label="Service sections" class="tabstrip" {@attach reveal} onfocusin={showTab}>
			<ul role="list">
				{#each tabs as [key, label] (key)}
					<li><a href={sectionHref(key)} aria-current={key === section ? 'page' : undefined}><Icon name={TABS[key]} />{label}</a></li>
				{/each}
			</ul>
		</nav>

		{#if gone}<p class="banner" tabindex="-1" bind:this={goneNote} data-subpage data-testid="kept-gone"><StatusIcon name="info" /> The {gone} page is not there for this app: {moved ? 'it was moved to another server' : 'a move that failed left it behind'}, so only its deploy history{isAdmin() ? ' and Delete are' : ' is'} left.</p>{/if}

		{#if svc.maintenance && !kept}<p class="banner" data-testid="maintenance-on"><StatusIcon name="warn" /> The maintenance page is on: visitors see it instead of the app. <a href="{servicePath(svc)}/domains#maint-title">Change it</a></p>{/if}

		<!-- On every tab: Environment and General are where a change is saved. -->
		{#if pending && !kept}<p class="hint" data-testid="pending-changes"><span aria-hidden="true">○</span> {pending}</p>{/if}

		<div class={{ split: !!setItems }} bind:clientWidth={splitWidth}>
			<div class={{ two: !!setItems }}>
				<!-- A phone gets one button above the page: a list at its end would be found after all the scrolling. -->
				{#if setItems && !screen.wide}<div class="jump"><MenuButton label="Jump to a setting" icon="list" items={setItems.map(({ label, icon, href }) => ({ label, icon, href }))} /></div>{/if}
				<!-- When the list stands at the right it comes after the page in reading order too. -->
				{#if setItems && !beside && screen.wide}<SideMenu label="Settings of {ctx.name}" items={setItems} current={page.url.hash ? `${sectionHref('')}${page.url.hash}` : ''} />{/if}
				<div class="pagebody">{#if !goneHere}{@render children()}{/if}</div>
				{#if setItems && beside}<SideMenu label="Settings of {ctx.name}" items={setItems} current={page.url.hash ? `${sectionHref('')}${page.url.hash}` : ''} />{/if}
			</div>
		</div>
	{/if}
{/if}

<style>
	.locked .actions,
	.locked p {
		margin: 0;
	}
	.locked .actions {
		margin-top: 0.75rem;
	}
	.locked p :global(.icon) {
		display: inline;
		width: 1rem;
		height: 1rem;
		vertical-align: -0.15em;
	}
	/* The reason is somebody's words, up to 200 characters with or without a space. */
	.locked span {
		overflow-wrap: anywhere;
	}
	.pagebody {
		min-width: 0;
	}
	.who {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		gap: 0.875rem;
		min-width: 0;
	}
	/* Beside the picture while the words have room; with large text on a small phone, under it. */
	.who > div {
		flex: 1 1 8rem;
		min-width: 0;
	}
	.sq {
		display: grid;
		place-items: center;
		flex: none;
		width: 2.625rem;
		height: 2.625rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--muted);
	}
	.split {
		container-type: inline-size;
	}
	@media (min-width: 56.25rem) {
		@container (min-width: 35rem) {
			.two {
				display: grid;
				grid-template-columns: minmax(0, 1fr) 13rem;
				gap: 1rem;
			}
		}
	}
	.jump {
		margin: 0 0 0.75rem;
	}
	/* Large text on the narrowest phone: the button's words go onto a second line. */
	.jump :global(.trigger) {
		white-space: normal;
	}
	/* A phone: the name with its state, one short line of facts with the environment, and one row of two buttons. */
	@media (max-width: 56.24rem) {
		.app-head > .who {
			display: flex;
			flex: 0 0 100%;
			flex-wrap: nowrap;
			align-items: flex-start;
			gap: 0.75rem;
		}
		.app-head > .who > .sq {
			flex: none;
			order: 0;
		}
		.app-head > .who > div {
			flex: 1 1 0;
			order: 0;
		}
		.subline {
			gap: 0 0.5rem;
		}
		.app-head > .actions {
			display: flex;
			flex: 0 0 100%;
			flex-wrap: wrap;
			gap: 0.5rem;
			margin-top: 0.5rem;
		}
		/* Deploy, or what stands in its place, takes the room that is left. */
		.app-head > .actions > button:not(:global(.icon-only)) {
			flex: 1 1 6rem;
			order: 0;
			margin: 0;
		}
		.app-head > .actions > :global(.more-menu) {
			order: 1;
			margin: 0;
		}
	}
</style>
