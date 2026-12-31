<script lang="ts">
	import { tabRemove } from '../../lib/tabstore';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, tick, onDestroy, untrack } from 'svelte';
	import { logout, signedOutReason } from '../../lib/api';
	import ConfirmDialog from '../../lib/ConfirmDialog.svelte';
	import { guard } from '../../lib/flow.svelte';
	import AccountMenu from '../../lib/AccountMenu.svelte';
	import Icon from '../../lib/Icon.svelte';
	import InfraServers from '../../lib/InfraServers.svelte';
	import ProjectBar from '../../lib/ProjectBar.svelte';
	import type QuickSearch from '../../lib/QuickSearch.svelte';
	import type UpdateDialog from '../../lib/UpdateDialog.svelte';
	import { glanceAtUpdate, updateState, keepFocus } from '../../lib/update.svelte';
	import { isAdmin } from '../../lib/me.svelte';
	import { areaOf, areas, currentItem, type NavItem } from '../../lib/nav';
	import { screen, setSidebar, sidebar } from '../../lib/screen.svelte';
	import Sidebar from '../../lib/Sidebar.svelte';
	import { bar } from '../../lib/bar.svelte';
	import Logo from '../../lib/Logo.svelte';
	import { closed, me } from '../../lib/me.svelte';
	import NeedsAdmin from '../../lib/NeedsAdmin.svelte';
	import RestoreNotice from '../../lib/RestoreNotice.svelte';
	import { confirmThisBrowser, forgetConfirmation } from '../../lib/push';
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import SelfStatus from '../../lib/SelfStatus.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';

	let { children } = $props();

	let confirmDialog: ConfirmDialog | undefined = $state();
	// The shell is there right after a sign-in (plan 0047): a push subscription in this browser is tied to the new
	// session, and another person's is deleted. A browser without one sends nothing.
	onMount(() => void confirmThisBrowser().catch(() => {}));
	// Signed in again: what the restore page left for the sign-in screen is done with.
	onMount(() => tabRemove('sd-restore-help'));
	onDestroy(forgetConfirmation);
	let menuOpen = $state(false);
	let menuButton: HTMLButtonElement | undefined = $state();
	let navEl: HTMLElement | undefined = $state();
	let mainEl: HTMLElement | undefined = $state();
	let barEl: HTMLElement | undefined = $state();

	const path = $derived(page.url.pathname);
	// Three areas in the top bar; the pages of the open one, or the path of the open project, are the row under it.
	const all = $derived(areas());
	const area = $derived(areaOf(path));
	const here = $derived(all.find((a) => a.id === area));
	const PROJECT_PAGES = /^\/((projects|services|databases)\/|compose$)/;
	const project = $derived(PROJECT_PAGES.test(path) ? (page.params.project ?? page.url.searchParams.get('project') ?? '') : '');

	const server = $derived(area === 'infra' && !closed('/servers') ? (page.params.name ?? page.url.searchParams.get('server') ?? 'local') : undefined);
	/** Focus goes to the button that undoes it: the one that was pressed is gone. */
	async function toggleSidebar(open: boolean) {
		setSidebar(open);
		await tick();
		document.getElementById(open ? 'sidebar-close' : 'sidebar-open')?.focus();
	}

	// The quick search is read from the server the first time it is asked for.
	let Search: typeof QuickSearch | undefined = $state();
	let search: QuickSearch | undefined = $state();
	async function openSearch() {
		menuOpen = false;
		Search ??= (await import('../../lib/QuickSearch.svelte')).default;
		await tick();
		search?.show();
	}
	const mac = /Mac|iPhone|iPad/.test(navigator.platform);

	// The update button and its dialog (plan 0054 D9): one read when the shell loads, the dialog only when it is opened.
	// The pages' own reads come first (their onMount runs before this one), so the shell asks with them.
	let Update: typeof UpdateDialog | undefined = $state();
	let updater: UpdateDialog | undefined = $state();
	async function openUpdate(closed?: () => unknown) {
		try {
			Update ??= (await import('../../lib/UpdateDialog.svelte')).default;
		} catch {
			// The file has another name in a newer version, which this page is older than: load anew.
			return void location.assign('/settings/updates');
		}
		await tick();
		updater?.show(async () => {
			await closed?.();
			await tick();
			// The button that opened it can be gone, after an update that worked: focus is not left on the page.
			if (document.activeElement === document.body) document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
		});
	}
	const offer = $derived(updateState.newer && isAdmin());
	// The Update button can go by itself (an update made elsewhere): focus that was on it is not left on the body.
	$effect.pre(() => {
		void offer;
		untrack(keepFocus);
	});
	onMount(() => {
		updateState.open = openUpdate;
		if (isAdmin()) glanceAtUpdate();
	});

	// The phone menu is the sidebar itself (D23). A route change closes it (focus then goes to the new page's h1,
	// as before); Escape closes it and returns focus to Menu; a click or tap outside the panel closes it and
	// leaves focus where the click put it.
	$effect(() => {
		void path;
		menuOpen = false;
	});
	async function closeMenu(refocus: boolean) {
		menuOpen = false;
		if (refocus) {
			await tick();
			menuButton?.focus();
		}
	}
	// Opening the menu brings it into view (the bar is sticky, the panel is in the flow below it); focus stays on Menu.
	async function toggleMenu() {
		menuOpen = !menuOpen;
		if (menuOpen) {
			await tick();
			navEl?.scrollIntoView({ block: 'start' });
		}
	}
	function onKeydown(e: KeyboardEvent) {
		// Escape belongs to an open dialog first.
		if (e.target instanceof Element && e.target.closest('dialog')) return;
		if (document.querySelector('dialog[open]')) return;
		// Ctrl+K cuts a line in the terminal, so only Cmd+K searches from there.
		if (e.key.toLowerCase() === 'k' && !e.altKey && !e.shiftKey && (e.metaKey || (e.ctrlKey && !(e.target instanceof Element && e.target.closest('.xterm'))))) {
			e.preventDefault();
			void openSearch();
		}
		if (e.key === 'Escape' && menuOpen) {
			e.preventDefault();
			void closeMenu(true);
		}
	}
	function onWindowClick(e: MouseEvent) {
		if (!menuOpen) return;
		const t = e.target as Node | null;
		const on = e.composedPath(); // what was pressed may be gone by now: the button changes its icon
		if ((navEl && on.includes(navEl)) || (menuButton && on.includes(menuButton))) return;
		// A click inside a dialog (the sign-out confirmation opens from the menu) is not a click outside the menu.
		if (t instanceof Element && t.closest('dialog')) return;
		menuOpen = false;
	}
	function skip(e: MouseEvent) {
		e.preventDefault();
		mainEl?.focus();
		mainEl?.scrollIntoView();
	}

	/** The server did not confirm the sign-out. Said until the person goes elsewhere or tries again. */
	let stillIn = $state(false);
	$effect(() => {
		void page.url.pathname;
		stillIn = false;
	});
	async function signOut() {
		stillIn = false;
		const { unsavedCodes, unsavedSecret } = guard;
		// Unsaved recovery codes are shown once: ask before ending the session, not after.
		if (guard.unsavedCodes) {
			const ok = await confirmDialog?.ask({
				title: 'Sign out and lose the recovery codes?',
				lines: ['You have new recovery codes on screen that are not marked as saved. If you sign out now they are lost, and your old codes no longer work.'],
				confirm: 'Sign out and lose codes'
			});
			if (!ok) return;
			guard.unsavedCodes = false; // a deliberate choice: the recovery-code page lets this navigation through
		}
		if (guard.unsavedSecret) {
			const ok = await confirmDialog?.ask({
				title: 'Sign out and lose the secret?',
				lines: ['A secret on screen is not marked as saved. It is not shown again.'],
				confirm: 'Sign out and lose the secret'
			});
			if (!ok) return;
			guard.unsavedSecret = false;
		}
		try {
			await logout();
		} catch {
			Object.assign(guard, { unsavedCodes, unsavedSecret });
			stillIn = true;
			return;
		}
		await goto('/signed-out?reason=signed_out');
	}

	// The sticky bar can wrap to two rows (320 px, enlarged text), so the scroll padding that keeps focus out from
	// under it comes from its real height. CSSOM setProperty is not an inline style attribute: the CSP allows it.
	onMount(() => {
		const root = document.documentElement;
		const apply = () => {
			const h = barEl && barEl.offsetHeight > 0 ? barEl.offsetHeight : 0;
			if (h > 0) root.style.setProperty('--scroll-padding-top', `${h + 16}px`);
			else root.style.removeProperty('--scroll-padding-top');
		};
		apply();
		const ro = new ResizeObserver(apply);
		if (barEl) ro.observe(barEl);
		// Going to the desktop layout closes the menu, so it is not open when the viewport shrinks again.
		const mq = matchMedia('(min-width: 56.25rem)');
		const onChange = () => {
			if (mq.matches) menuOpen = false;
			apply();
		};
		mq.addEventListener('change', onChange);
		addEventListener('resize', onChange); // some mobile browsers do not fire the media query's change event
		return () => {
			ro.disconnect();
			mq.removeEventListener('change', onChange);
			removeEventListener('resize', onChange);
			root.style.removeProperty('--scroll-padding-top');
		};
	});

	const onSignedOut = (code: string) => void goto(`/signed-out?reason=${signedOutReason(code)}`);
</script>

{#snippet link(it: NavItem, current: boolean)}
	<li><a href={it.href} aria-current={current ? (path === it.href ? 'page' : 'true') : undefined} onclick={() => closeMenu(false)}><Icon name={it.icon} /><span>{it.label}</span></a></li>
{/snippet}

<svelte:window onkeydown={onKeydown} onclick={onWindowClick} />

<a class="skip" href="#main" onclick={skip}>Skip to main content</a>

<ConfirmDialog bind:this={confirmDialog} />
{#if Search}<Search bind:this={search} />{/if}
{#if Update}<Update bind:this={updater} />{/if}

<div class="shell">
	<header class="bar" bind:this={barEl}>
		{#if screen.wide}
			{#if !sidebar.open}<button type="button" id="sidebar-open" class="open-side" onclick={() => toggleSidebar(true)} title="Open sidebar"><Icon name="expand" /><span class="sr">Open sidebar</span></button>{/if}
			<a class="brand" href="/"><Logo /> ServerDock</a>
			{#if !sidebar.open}
				<nav aria-label="Main" class="areas">
					{#each all as a (a.id)}<a href={a.href} aria-current={a.id === area ? (path === a.href ? 'page' : 'true') : undefined}>{a.title}</a>{/each}
				</nav>
			{/if}
			{#if offer}
				<button type="button" class="update" onclick={() => openUpdate()}><span class="dot" aria-hidden="true"></span><Icon name="download" /><span>Update</span><span class="sr"> ServerDock: version {updateState.latest} is ready</span></button>
			{/if}
			<button type="button" class={['find', { after: offer }]} onclick={openSearch}><Icon name="search" /><span>Search or jump to…</span><kbd aria-hidden="true">{mac ? '⌘' : 'Ctrl '}K</kbd></button>
			<AccountMenu {signOut} {path} />
		{:else}
			{#if bar.title}
				<div class="brand"><Logo /><p class="bar-title">{bar.title}</p>{#if bar.state}<span aria-hidden="true"><StateBadge state={bar.state} instances={bar.instances} short /></span>{/if}</div>
			{:else}
				<span class="brand"><Logo /> ServerDock</span>
			{/if}
			<div class="tools">
				<button bind:this={menuButton} type="button" class="menu-button" aria-expanded={menuOpen} aria-controls="main-nav" onclick={toggleMenu}><Icon name={menuOpen ? 'close' : 'menu'} /><span class="sr">Menu</span></button>
				<AccountMenu {signOut} {path} />
			</div>
		{/if}
	</header>

	{#if !screen.wide}
		<div id="main-nav" class={['drawer', { open: menuOpen }]} bind:this={navEl}>
			<nav aria-label="Main">
				<div class="drawer-top">
					<button type="button" onclick={openSearch}><Icon name="search" /> Search</button>
					<button type="button" onclick={() => closeMenu(true)}><Icon name="close" /> Close navigation</button>
				</div>
				{#if offer}
					<ul class="extra">
						<li><button type="button" class="update" onclick={() => { menuOpen = false; menuButton?.focus(); void openUpdate(); }}><span class="dot" aria-hidden="true"></span><Icon name="download" /><span>Update ServerDock to {updateState.latest}</span></button></li>
					</ul>
				{/if}
				{#each all as a (a.id)}
					<p class="group" id="g-{a.id}">{a.title}</p>
					<ul aria-labelledby="g-{a.id}">
						{#each a.items as it (it.href)}{@render link(it, currentItem(a.items, path) === it)}{/each}
					</ul>
				{/each}
			</nav>
		</div>
	{/if}

	<div class="body">
		{#if screen.wide && sidebar.open}<Sidebar areas={all} {area} {path} {server} onclose={() => toggleSidebar(false)} />{/if}
		<div class={['col', { beside: screen.wide && sidebar.open }]}>
			{#if screen.wide && project}
				<div class="sub"><ProjectBar {project} app={page.params.name} database={path.startsWith('/databases/')} {path} /></div>
			{:else if screen.wide && !sidebar.open && here && area !== 'settings' && here.items.length > 1}
				<nav class="sub" aria-label="{here.title} pages">
					{#each here.items as it (it.href)}<a href={it.href} aria-current={currentItem(here.items, path) === it ? (path === it.href ? 'page' : 'true') : undefined}>{it.label}</a>{/each}
				</nav>
			{/if}
			{#if me.role === 'admin'}<RestoreNotice />{/if}
			<div class={['page', { infra: screen.wide && !sidebar.open && server }]}>
				{#if screen.wide && !sidebar.open && server}<InfraServers {path} {server} />{/if}
				<main id="main" tabindex="-1" bind:this={mainEl}>
					{#if stillIn}<p role="alert"><StatusIcon name="error" /> You may still be signed in: the server did not confirm it. Try again.</p>{/if}
					{#if closed(path)}<NeedsAdmin />{:else}
						<!-- Another service, database or project is another page: nothing read or typed for one is shown or sent for the next. -->
						{#key `${JSON.stringify(page.params)}${page.url.searchParams.get('project')}`}{@render children()}{/key}
					{/if}
				</main>
			</div>
			<aside class="status" aria-label="ServerDock status"><SelfStatus {onSignedOut} /></aside>
		</div>
	</div>
</div>

<style>
	.shell {
		display: flex;
		flex-direction: column;
		min-height: 100vh;
		min-height: 100dvh;
	}
	.bar {
		position: sticky;
		top: 0;
		z-index: 10;
		display: flex;
		align-items: center;
		gap: 0.25rem 1.5rem;
		min-height: var(--bar-height);
		padding: 0 1.5rem;
		background: var(--bg);
		border-bottom: 1px solid var(--line);
	}
	.brand {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		font-weight: 650;
		text-decoration: none;
	}
	.areas,
	nav.sub {
		display: flex;
		align-self: stretch;
		gap: 1.5rem;
	}
	/* The open area and the open page have a line on the bottom edge of their row, and the text colour. */
	.areas a,
	nav.sub a,
	.sub :global(.ptabs a) {
		position: relative;
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	.areas a:hover,
	nav.sub a:hover,
	.sub :global(.ptabs a:hover),
	.areas a[aria-current],
	nav.sub a[aria-current],
	.sub :global(.ptabs a[aria-current]) {
		color: var(--text);
	}
	.areas a[aria-current]::after,
	nav.sub a[aria-current]::after,
	.sub :global(.ptabs a[aria-current]::after) {
		content: '';
		position: absolute;
		inset: auto 0 -1px;
		border-bottom: 2px solid var(--text);
	}
	.find {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		width: min(20rem, 28vw);
		margin-left: auto;
		padding: 0 0.5rem 0 0.75rem;
		border-color: var(--field);
		background: var(--surface);
		color: var(--muted);
		font-weight: 400;
	}
	.update {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		margin-left: auto;
		border-radius: 999px;
	}
	.update :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.dot {
		width: 0.5rem;
		height: 0.5rem;
		flex: none;
		/* a border, so the colour is kept by the icon-and-border rule of the status colours */
		border: 0.25rem solid var(--ok);
		border-radius: 50%;
	}
	.find.after {
		margin-left: -0.75rem;
	}
	.extra {
		margin-top: 0.75rem;
	}
	.extra .update {
		width: 100%;
		justify-content: flex-start;
		border-radius: 0.5rem;
		padding: 0 0.625rem;
		gap: 0.625rem;
	}
	@media (forced-colors: active) {
		.dot {
			border-color: CanvasText;
		}
	}
	.find span {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.find :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	kbd {
		margin-left: auto;
		padding: 0 0.375rem;
		border: 1px solid var(--line-2);
		border-radius: 0.25rem;
		font: 0.75rem/1.5 var(--font);
		white-space: nowrap;
	}
	.beside {
		border-left: 1px solid var(--line);
	}
	.open-side {
		display: grid;
		place-items: center;
		margin-right: -0.75rem;
		padding: 0;
	}
	.body {
		flex: 1;
		display: flex;
	}
	.col {
		flex: 1;
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.sub {
		display: flex;
		flex-wrap: wrap;
		min-height: 2.75rem;
		padding: 0 1.5rem;
		border-bottom: 1px solid var(--line);
	}
	/* The page stands between two thin dashed lines on a wide screen. */
	.page {
		flex: 1;
		width: 100%;
		max-width: 88rem;
		margin: 0 auto;
	}
	.page.infra {
		display: grid;
		grid-template-columns: 15rem minmax(0, 1fr);
	}
	main {
		width: 100%;
		min-width: 0;
		padding: 2.25rem 1.5rem 3rem; /* the sides line up with the bars above and below */
	}
	main:focus {
		outline: none;
	}
	@media (min-width: 90rem) {
		.col:not(.beside) .page {
			border-inline: 1px dashed var(--line-2);
		}
	}
	.status {
		padding: 0 1.5rem;
		border-top: 1px solid var(--line);
	}
	/* What ServerDock itself uses stays in view on a desktop; on a low window (or with large text) it ends the page. */
	@media (min-width: 56.25rem) and (min-height: 37.5rem) {
		.status {
			position: sticky;
			bottom: 0;
			z-index: 5;
			background: var(--bg);
		}
	}
	.skip {
		position: absolute;
		left: 0.5rem;
		top: -4rem;
		z-index: 20;
		background: var(--surface);
		color: var(--text);
		border: 2px solid var(--text);
		border-radius: 0.625rem;
		padding: 0.75rem 1rem;
		min-height: var(--target);
	}
	.skip:focus {
		top: 0.5rem;
	}

	/* D6: the one phone breakpoint, just under 900 px (custom properties cannot be used in media queries). */
	@media (max-width: 56.24rem) {
		/* The bar wraps when the text is enlarged (a 200 % root font at 320 px), so the menu button is never pushed off screen. */
		.bar {
			flex-wrap: wrap;
			justify-content: space-between;
			gap: 0.25rem 0.75rem;
			padding: 0.25rem 0.75rem 0.25rem 1rem;
		}
		.bar .brand {
			/* with large text the Menu button goes to its own line rather than squeezing the name and state */
			flex: 1 1 11rem;
			flex-wrap: wrap;
			min-width: 0;
		}
		.bar-title {
			margin: 0;
			/* the badge wraps under the name before the name is squeezed */
			flex: 1 1 7rem;
			min-width: min(7rem, 100%);
			overflow: hidden;
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
			overflow-wrap: anywhere;
		}
		.tools {
			display: flex;
			align-items: center;
			gap: 0.5rem;
		}
		.menu-button {
			display: grid;
			place-items: center;
			padding: 0;
		}
		.drawer-top button {
			display: inline-flex;
			align-items: center;
			gap: 0.5rem;
		}
		/* The menu, in the flow under the bar. Closed it is display:none, so its links are not in the tab order or the
		   accessibility tree. Open, the page scrolls to reach all of it. */
		.drawer {
			display: none;
			padding: 0.75rem;
			background: var(--surface-soft);
			border-bottom: 1px solid var(--field);
		}
		.drawer.open {
			display: block;
		}
		.drawer-top {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			justify-content: space-between;
			gap: 0.5rem;
		}
		.group {
			margin: 1rem 0 0.25rem;
			padding: 0 0.625rem;
			color: var(--faint);
			font-size: 0.75rem;
			font-weight: 600;
			letter-spacing: 0.08em;
			text-transform: uppercase;
		}
		ul {
			list-style: none;
			margin: 0;
			padding: 0;
		}
		.drawer a {
			display: flex;
			align-items: center;
			gap: 0.625rem;
			min-height: var(--target);
			padding: 0 0.625rem;
			border-radius: 0.5rem;
			color: var(--muted);
			font-weight: 500;
			text-decoration: none;
		}
		.drawer a:hover,
		.drawer a[aria-current] {
			background: var(--surface-2);
			color: var(--text);
		}
		main {
			padding: 1.25rem min(1rem, 5vw) 2.5rem;
		}
		.status {
			padding: 0 1rem;
		}
	}
	/* Forced colours: the current item gets an outline (the background is dropped), and focus keeps its own ring. */
	@media (forced-colors: active) {
		.drawer a[aria-current] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
		.drawer a:focus-visible {
			outline: var(--focus-width) solid Highlight;
			outline-offset: 2px;
		}
	}
</style>
