<script lang="ts">
	import { reveal } from '../../../../lib/reveal';
	import Empty from '../../../../lib/Empty.svelte';
	import Icon, { type NavIcon } from '../../../../lib/Icon.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	import { getService } from '../../../../lib/services';
	import { deployLines } from '../../../../lib/pushcheck';
	// The frame of one project's pages (plan 0051): its name, what can be created, the tabs, and the menu of a service.
	// The services are read on load, on return to the tab, on Refresh and after an action; no polling unless one is deploying.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, type Snippet } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import EnvironmentSwitcher from '../../../../lib/EnvironmentSwitcher.svelte';
	import GuideLink from '../../../../lib/GuideLink.svelte';
	import MenuButton, { type MenuEntry } from '../../../../lib/MenuButton.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import ProjectDialog, { type Shown } from '../../../../lib/ProjectDialog.svelte';
	import PowerDialog from '../../../../lib/PowerDialog.svelte';
	import { alsoStarts } from '../../../../lib/power';
	import PopMenu from '../../../../lib/PopMenu.svelte';
	import RestoreHold from '../../../../lib/RestoreHold.svelte';
	import { ApiError, runAction } from '../../../../lib/api';
	import { isAdmin } from '../../../../lib/me.svelte';
	import { LOCKED_REFUSAL } from '../../../../lib/lock';
	import { previewNumber } from '../../../../lib/previews';
	import { createEntries } from '../../../../lib/projectcreate';
	import { ProjectCtx, setProject } from '../../../../lib/project.svelte';
	import { screen } from '../../../../lib/screen.svelte';
	import { docUrl } from '../../../../lib/site';
	import { loadErrorMessage, mutationMessage, type Service } from '../../../../lib/services';
	import { serviceEntries, type ServiceDo } from '../../../../lib/servicemenu';
	import { builtHere } from '../../../../lib/versions';

	let { children }: { children: Snippet } = $props();
	const project = page.params.project ?? '';
	const ctx = setProject(new ProjectCtx(project));
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let busy = false;
	let power: PowerDialog | undefined = $state();
	let previewSaid: HTMLElement | undefined = $state();
	let tabs: HTMLElement | undefined = $state();
	// On a narrow window the tabs scroll sideways: the current one is brought into view.
	$effect(() => {
		void page.url.pathname;
		const a = tabs?.querySelector<HTMLElement>('[aria-current]');
		if (a && tabs) tabs.scrollLeft = a.offsetLeft - 48;
	});
	let over: ProjectDialog | undefined = $state();
	const show = (what: Shown) => void over?.open(what);

	onMount(() => {
		ctx.focusAlert = () => void tick().then(() => alerts?.focus());
		void ctx.load();
	});
	onDestroy(() => ctx.stop());
	const back = () => document.visibilityState === 'visible' && !ctx.loading && void ctx.load();

	const base = $derived(ctx.ref?.environment_of || project);
	const server = $derived(ctx.list[0]?.server && ctx.list[0].server !== 'local' ? ctx.list[0].server : '');
	const fresh = $derived(!ctx.known && isAdmin() && page.url.searchParams.has('new') && /^[a-z][a-z0-9-]{0,29}$/.test(project));
	const held = $derived(ctx.list.filter((s) => s.restore_held).map((s) => s.service));
	const root = $derived(`/projects/${encodeURIComponent(project)}`);
	const TABS: [string, string, NavIcon][] = [
		['', 'Canvas', 'arrange'],
		['grid', 'Grid', 'overview'],
		['variables', 'Variables', 'code'],
		['networks', 'Networks', 'link'],
		['previews', 'Previews', 'eye'],
		['settings', 'Settings', 'settings']
	];
	const create: MenuEntry[] = [
		...createEntries(project, show),
		'separator',
		{ label: 'Copy project', icon: 'archive', href: `/services/clone?project=${encodeURIComponent(project)}` }
	];

	/** Asks, sends one action, reads the services again and says what was queued. */
	async function act(title: string, lines: string[], confirm: string, send: () => Promise<string>) {
		if (busy) return void (ctx.status = 'Another action is running. Try again when it finishes.');
		if (!(await confirmDialog?.ask({ title, lines, confirm }))) return;
		busy = true;
		ctx.error = null;
		ctx.status = 'Request sent, waiting for the answer…';
		try {
			const said = await send();
			await ctx.load();
			ctx.status = said;
			await tick();
			alerts?.focusStatus();
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			const msg = (await loadErrorMessage(e)) === undefined ? undefined : mutationMessage(e);
			await ctx.load();
			if (msg !== undefined) await ctx.alert(msg);
		} finally {
			busy = false;
		}
	}
	const after = ' It runs in the background.';
	/** Read again when the question opens: what was last found about the branch stands in it (plan 0066). */
	async function buildAndDeploy(card: Service) {
		const ref = card.service;
		const end = begin('Reading the service…');
		if (!end) return;
		const s = await getService(ref).catch(() => card);
		end();
		ctx.status = '';
		const found = s.push_check ? deployLines(s.push_check) : [];
		await act(`Build and deploy ${ref}?`, [`Builds the newest commit of ${s.git?.branch}, then deploys it when the build succeeds.`, ...found, ...alsoStarts(s)], 'Build and deploy', async () => {
			const out = await runAction<{ build: number; status: string }>('builds.start', { service: ref });
			return out.status === 'duplicate' ? `That commit was already built or queued: build #${out.build}.` : `Build #${out.build} queued. It builds, then deploys.${after}`;
		});
	}
	const todo: ServiceDo = {
		get admin() {
			return isAdmin();
		},
		deploy: (s: Service) => {
			const ref = s.service;
			if (s.lock) return void (ctx.status = LOCKED_REFUSAL);
			if (s.git) return void buildAndDeploy(s);
			const line = builtHere(s.image_ref)
				? "Runs the image of the newest upload that built. To deploy new code, run serverdock up again in the app's folder."
				: `Starts a new deploy. It pulls ${s.image_ref} again, so a moving tag such as latest may bring a newer version.`;
			void act(`Deploy ${ref}?`, [line, ...alsoStarts(s)], 'Deploy', async () => {
				const out = await runAction<{ deploy: number }>('services.deploy', { service: ref });
				return `Deploy queued as deploy #${out.deploy}.${after}`;
			});
		},
		restart: (s: Service) => {
			const ref = s.service;
			void act(`Restart ${ref}?`, ['Its containers restart. An app with one copy is down while it restarts.'], 'Restart now', async () => {
				await runAction('services.restart', { service: ref });
				return `Restart queued.${after}`;
			});
		},
		stop: (s: Service) => void power?.stop(s),
		start: (s: Service) => void power?.start(s),
		show: (kind, s: Service) => show({ kind, name: s.name })
	};
	ctx.menu = (s) => serviceEntries(s, todo);
	ctx.create = () => (isAdmin() ? createEntries(project, show) : []);

	/** A service made in a dialog: the page stays, and the new card has focus. */
	async function made(name: string, said: string) {
		over?.created();
		await ctx.load();
		ctx.status = said;
		await tick();
		const card = document.querySelector<HTMLElement>(`#main [data-service="${CSS.escape(name)}"] [data-open]`);
		if (card) card.focus();
		else focusSaid();
	}
	const focusSaid = () => (ownPage ? previewSaid?.focus() : alerts?.focusStatus());

	/** One request at a time, shared with deploy and restart. */
	function begin(label: string) {
		if (busy) return void (ctx.status = 'Another action is running. Try again when it finishes.'), null;
		busy = true;
		ctx.error = null;
		ctx.status = label;
		return () => void (busy = false);
	}
	async function powerQueued(message: string) {
		await ctx.load();
		ctx.status = message;
		await tick();
		focusSaid();
	}

	async function heldDone(message: string) {
		await ctx.load();
		ctx.status = message;
		await tick();
		focusSaid();
	}
	async function heldFailed(e: unknown) {
		const msg = await loadErrorMessage(e);
		if (msg !== undefined) await ctx.alert(msg);
	}
	// Previews and Networks have their own messages and Refresh.
	const ownPage = $derived(/\/(previews|networks)\/?$/.test(page.url.pathname));
	const tabName = $derived(TABS.find(([seg]) => seg && page.url.pathname.replace(/\/$/, '').endsWith(`${root}/${seg}`))?.[1] ?? '');
	/** Each tab has one guide link, in the head. */
	const guide = $derived((
		{ Previews: [docUrl('guides/previews/'), 'previews'], Networks: [docUrl('guides/networks/'), 'networks'], Variables: [docUrl('guides/shared-variables/'), 'shared variables'] } as Record<string, string[]>
	)[tabName] ?? [docUrl('guides/project-page/'), 'the project page']);
</script>

<svelte:head>
	<title>{tabName ? `${tabName} · ` : ''}{project} · Projects · ServerDock</title>
</svelte:head>
<svelte:document onvisibilitychange={back} />

<div class="head">
	<div>
		<!-- With room for it, the bar above says the same. -->
		{#if !screen.wide}<p class="eyebrow"><a href="/projects">Projects</a>{#if ctx.ref?.environment_of}{' '}/ {base}{/if}</p>{/if}
		<PageHeading>{ctx.known || fresh ? ctx.title || project : 'Project not found'}</PageHeading>
		{#if ctx.services && fresh}<p class="sub">New project. It is saved with its first service.</p>{/if}
		{#if ctx.services && ctx.known}<p class="sub">{#if ctx.title}Address name: {base}{' · '}{/if}{ctx.list.length} {ctx.list.length === 1 ? 'service' : 'services'}{#if ctx.ref?.environment}{' · '}{ctx.ref.environment}{#if ctx.ref.environment_of}{' '}of {base}{/if}{/if}{#if server}{' · '}on {server}{/if}</p>{/if}
		{#if !screen.wide && ctx.ref?.environment && !previewNumber(ctx.ref.environment)}<EnvironmentSwitcher {project} current={ctx.ref.environment} />{/if}
	</div>
	{#if ctx.known}
		<div class="actions">
			<GuideLink href={guide[0]} about={guide[1]} />
			{#if !ownPage || !ctx.services}<RefreshButton onclick={() => !ctx.loading && ctx.load(true)} busy={ctx.loading} />{/if}
			{#if isAdmin()}<div class="create"><MenuButton label="Create" icon="plus" items={create} /></div>{/if}
		</div>
	{/if}
</div>

{#if ctx.known}
	<nav aria-label="Project pages" class="tabstrip" {@attach reveal} bind:this={tabs}>
		<ul role="list">
			{#each TABS as [seg, label, icon] (seg)}
				{const href = $derived(seg ? `${root}/${seg}` : root)}
				<li><a {href} aria-current={page.url.pathname.replace(/\/$/, '') === href ? 'page' : undefined}><Icon name={icon} />{label}</a></li>
			{/each}
		</ul>
	</nav>
{/if}

<!-- Previews and Networks have their own messages and Refresh: one of each on a page. -->
{#if !ownPage}<Alerts error={ctx.error} status={ctx.status} bind:this={alerts} />
{:else}
	{#if ctx.error}<p class="note" role="alert">{ctx.error}</p>{/if}
	<p class="note" role="status" tabindex="-1" bind:this={previewSaid}>{ctx.status}</p>
{/if}
<ConfirmDialog bind:this={confirmDialog} />
<PopMenu />
<PowerDialog bind:this={power} queued={powerQueued} failed={heldFailed} {begin} say={(message) => (ctx.status = message)} />
<!-- Read again on close: a dialog may have changed what the services are. -->
<ProjectDialog bind:this={over} {project} onclose={() => void ctx.load()} onmade={made} />

{#if ctx.error && !ctx.services}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the project. Use Refresh to try again.</p>
{:else if !ctx.services}
	<p class="note">Loading the project…</p>
{:else if !ctx.known && !fresh}
	<Empty><p>There is no project called <code>{project}</code>. It may have been deleted.</p><p><a class="button" href="/projects">Back to your projects</a></p></Empty>
{:else}
	{#if held.length}<RestoreHold refs={held} done={heldDone} failed={heldFailed} />{/if}
	{@render children()}
{/if}

<style>
	.tabstrip {
		position: relative; /* the open tab is measured from here when it is scrolled into view */
	}
	/* A phone: the environment and "Create" share a row. */
	@media (max-width: 56.24rem) {
		.head > div > :global(.envswitch) {
			flex: 1 1 10rem;
			order: 4;
		}
		.head .actions .create {
			flex: 0 1 auto;
		}
		.head > div > :global(.envswitch > button) {
			width: 100%;
		}
		.head > div > :global(.envswitch .face) {
			width: 100%;
			justify-content: space-between;
		}
	}
</style>
