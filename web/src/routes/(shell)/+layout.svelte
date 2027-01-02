<script lang="ts">
	import { tabRemove } from '../../lib/tabstore';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, tick, onDestroy, untrack } from 'svelte';
	import { logout, signedOutReason } from '../../lib/api';
	import ConfirmDialog from '../../lib/ConfirmDialog.svelte';
	import { guard } from '../../lib/flow.svelte';
	import AccountMenu from '../../lib/AccountMenu.svelte';
	import HeaderTools from '../../lib/HeaderTools.svelte';
	import Icon from '../../lib/Icon.svelte';
	import ServerSwitcher, { perServer } from '../../lib/ServerSwitcher.svelte';
	import ProjectBar from '../../lib/ProjectBar.svelte';
	import type QuickSearch from '../../lib/QuickSearch.svelte';
	import type UpdateDialog from '../../lib/UpdateDialog.svelte';
	import { glanceAtUpdate, updateState, keepFocus, sawVersion } from '../../lib/update.svelte';
	import { isAdmin } from '../../lib/me.svelte';
	import { areaOf, currentItem, menuAreas, type NavItem } from '../../lib/nav';
	import { GUIDES_URL, ISSUES_URL } from '../../lib/site';
	import { screen, setSidebar, sidebar } from '../../lib/screen.svelte';
	import Sidebar from '../../lib/Sidebar.svelte';
	import Logo from '../../lib/Logo.svelte';
	import { closed, me } from '../../lib/me.svelte';
	import NeedsAdmin from '../../lib/NeedsAdmin.svelte';
	import RestoreNotice from '../../lib/RestoreNotice.svelte';
	import { confirmThisBrowser, forgetConfirmation } from '../../lib/push';
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import SelfStatus from '../../lib/SelfStatus.svelte';
	import SettingsMenu from '../../lib/SettingsMenu.svelte';
	import { startStatusPolling, type Status } from '../../lib/status';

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
	// ServerDock's own figures: one poller for the whole shell, wherever they are shown.
	let own: Status = $state({ state: 'unknown' });
	onMount(() => {
		const poller = startStatusPolling(
			(s) => {
				own = s;
				if (s.state === 'ok') sawVersion(s.version);
			},
			(code) => onSignedOut(code)
		);
		return () => poller.stop();
	});

	// Three areas; the menu lists the pages of each, and with the menu closed they are tabs above the page.
	const all = $derived(menuAreas());
	const area = $derived(areaOf(path));
	const here = $derived(all.find((a) => a.id === area));
	const PROJECT_PAGES = /^\/((projects|services|databases)\/|compose$)/;
	const project = $derived(PROJECT_PAGES.test(path) ? (page.params.project ?? page.url.searchParams.get('project') ?? '') : '');

	const switcher = $derived(perServer(path) && !closed('/servers'));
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
	// The phone menu covers the screen: focus goes in (to its Close button) and comes back to Menu.
	let closeButton: HTMLButtonElement | undefined = $state();
	async function toggleMenu() {
		menuOpen = !menuOpen;
		if (menuOpen) {
			await tick();
			navEl?.scrollTo(0, 0);
			closeButton?.focus();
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
			// Only the phone has a bar across the top; on a wide screen the menu is beside the page.
			const h = barEl && !matchMedia('(min-width: 56.25rem)').matches ? barEl.offsetHeight : 0;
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
	<li><a href={it.href} aria-current={current ? (path === it.href ? 'page' : 'true') : undefined} onclick={() => closeMenu(path === it.href)}><Icon name={it.icon} /><span>{it.label}</span></a></li>
{/snippet}

<svelte:window onkeydown={onKeydown} />

<a class="skip" href="#main" onclick={skip}>Skip to main content</a>

<ConfirmDialog bind:this={confirmDialog} />
{#if Search}<Search bind:this={search} />{/if}
{#if Update}<Update bind:this={updater} />{/if}

<div class={['shell', { folded: screen.wide && !sidebar.open }]}>
	<header class={screen.wide ? 'menu' : 'bar'} bind:this={barEl} inert={menuOpen}>
		{#if screen.wide}
			<div class="menu-head">
				{#if !sidebar.open}<button type="button" id="sidebar-open" class="icon-only" onclick={() => toggleSidebar(true)} title="Open sidebar"><Icon name="expand" /><span class="sr">Open sidebar</span></button>{/if}
				<a class="brand" href="/"><Logo /> ServerDock</a>
			</div>
			{#if sidebar.open}
				<Sidebar areas={all} {path} />
			{:else}
				<nav aria-label="Main" class="areas">
					{#each all as a (a.id)}<a href={a.href} aria-current={a.id === area ? (path === a.href ? 'page' : 'true') : undefined}>{a.title}</a>{/each}
				</nav>
			{/if}
			<div class="menu-foot">
				{#if offer}
					<button type="button" class="update" onclick={() => openUpdate()}><Icon name="download" /><span>Update</span><span class="sr"> ServerDock: version {updateState.latest} is ready</span><span class="new" aria-hidden="true"></span></button>
				{/if}
				{#if sidebar.open}
					<div class="help">
						<a class="button" href={GUIDES_URL} target="_blank" rel="noopener noreferrer"><Icon name="book" />Guides<span class="sr"> (opens a new tab)</span><span class="out" aria-hidden="true"><Icon name="external" /></span></a>
						<a class="button" href={ISSUES_URL} target="_blank" rel="noopener noreferrer"><Icon name="question" />Support<span class="sr"> (opens a new tab)</span><span class="out" aria-hidden="true"><Icon name="external" /></span></a>
					</div>
					<div class="account">
						<AccountMenu {signOut} {path} row />
						<button type="button" id="sidebar-close" class="icon-only quiet" onclick={() => toggleSidebar(false)} title="Close sidebar"><Icon name="collapse" /><span class="sr">Close sidebar</span></button>
					</div>
					<SelfStatus status={own} />
				{:else}
					<HeaderTools {openSearch} {mac} {path} />
					<AccountMenu {signOut} {path} />
				{/if}
			</div>			{:else}
				<a class="brand" href="/"><Logo /> ServerDock</a>
				<div class="tools">
					<button type="button" class="icon-only quiet" onclick={openSearch} title="Search or jump to"><Icon name="search" /><span class="sr">Search or jump to…</span></button>
					<HeaderTools {openSearch} {mac} {path} bare />
					<button bind:this={menuButton} type="button" class="menu-button icon-only quiet" aria-expanded={menuOpen} aria-controls="main-nav" onclick={toggleMenu}><Icon name="menu" /><span class="sr">Menu</span></button>
				</div>
			{/if}
	</header>
	{#if !screen.wide}
		<div id="main-nav" class={['drawer', { open: menuOpen }]} bind:this={navEl}>
			<div class="drawer-top">
				<!-- The header already says it; here it is only the look. -->
				<span class="brand" aria-hidden="true"><Logo /> ServerDock</span>
				<button type="button" class="icon-only quiet" onclick={openSearch} title="Search"><Icon name="search" /><span class="sr">Search</span></button>
				<button bind:this={closeButton} type="button" class="icon-only quiet" onclick={() => closeMenu(true)} title="Close navigation"><Icon name="close" /><span class="sr">Close navigation</span></button>
			</div>
			<nav aria-label="Main">
				{#if offer}
					<ul class="extra">
						<li><button type="button" class="update" onclick={() => { menuOpen = false; menuButton?.focus(); void openUpdate(); }}><span class="dot" aria-hidden="true"></span><Icon name="download" /><span>Update ServerDock to {updateState.latest}</span></button></li>
					</ul>
				{/if}
				{#each all as a (a.id)}
					<p class="group" id="g-{a.id}">{a.title}</p>
					{#if a.id === 'settings'}
						<SettingsMenu {path} id="g-{a.id}" onpick={() => closeMenu(false)} />
					{:else}
						<ul aria-labelledby="g-{a.id}">
							{#each a.items as it (it.href)}{@render link(it, currentItem(a.items, path) === it)}{/each}
						</ul>
					{/if}
				{/each}
			</nav>
			<div class="drawer-foot">
				<nav class="help" aria-label="Help">
					<a class="button" href={GUIDES_URL} target="_blank" rel="noopener noreferrer"><Icon name="book" />Guides<span class="sr"> (opens a new tab)</span></a>
					<a class="button" href={ISSUES_URL} target="_blank" rel="noopener noreferrer"><Icon name="question" />Support<span class="sr"> (opens a new tab)</span></a>
				</nav>
				<section aria-label="Account"><AccountMenu {signOut} {path} row /></section>
				<aside aria-label="ServerDock status"><SelfStatus status={own} /></aside>
			</div>
		</div>
	{/if}

	<div class="col" inert={menuOpen}>
		{#if screen.wide && sidebar.open}
			<section class="topline" aria-label="Top bar">
				{#if switcher}<ServerSwitcher />{/if}
				<div class="end"><HeaderTools {openSearch} {mac} {path} /></div>
			</section>
		{/if}
		<div class="sheet">
		{#if screen.wide && project}
			<div class="path-line"><ProjectBar {project} app={page.params.name} database={path.startsWith('/databases/')} /></div>
		{:else if screen.wide && !sidebar.open && here && area !== 'settings' && here.items.length > 1}
			<nav class="sub" aria-label="{here.title} pages">
				{#each here.items as it (it.href)}<a href={it.href} aria-current={currentItem(here.items, path) === it ? (path === it.href ? 'page' : 'true') : undefined}>{it.label}</a>{/each}
			</nav>
		{/if}
		{#if me.role === 'admin'}<RestoreNotice />{/if}
		<div class="page">
			{#if screen.wide && !sidebar.open && switcher}<div class="picker"><ServerSwitcher /></div>{/if}
				<main id="main" tabindex="-1" bind:this={mainEl}>
					{#if stillIn}<p role="alert"><StatusIcon name="error" /> You may still be signed in: the server did not confirm it. Try again.</p>{/if}
					{#if closed(path)}<NeedsAdmin />{:else}
						<!-- Another service, database or project is another page: nothing read or typed for one is shown or sent for the next. -->
						{#key `${JSON.stringify(page.params)}${page.url.searchParams.get('project')}`}{@render children()}{/key}
					{/if}
				</main>
		</div>
		{#if screen.wide && !sidebar.open}<aside class="status" aria-label="ServerDock status"><SelfStatus status={own} /></aside>{/if}
		</div>
	</div>
</div>

<style>
	.shell {
		display: flex;
		align-items: stretch;
		gap: 0.5rem;
		min-height: 100vh;
		min-height: 100dvh;
		padding: 0.5rem;
	}
	.menu,
	.sheet {
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.menu {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
		flex: none;
		width: 14.5rem;
		min-width: 0;
		padding: 0.75rem 0.5625rem 0.5rem;
	}
	/* The menu stays in view beside a long page; on a low window it is as long as it is and scrolls with the page. */
	@media (min-height: 37.5rem) {
		.shell:not(.folded) .menu {
			position: sticky;
			top: 0.5rem;
			align-self: flex-start;
			height: calc(100vh - 1rem);
			height: calc(100dvh - 1rem);
		}
	}
	.menu-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem;
	}
	.brand {
		display: flex;
		flex: 1 1 auto;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		padding-left: 0.5rem;
		font-size: 0.9375rem;
		font-weight: 650;
		text-decoration: none;
	}
	.quiet {
		border-color: transparent;
		background: none;
		color: var(--muted);
	}
	.menu-foot {
		display: grid;
		gap: 0.5rem;
		margin-top: auto;
		padding-top: 0.625rem;
		border-top: 1px solid var(--line);
	}
	/* The account and the way to close the menu: two boxes of one height. */
	.account {
		position: relative; /* the account panel is as wide as this row */
		display: flex;
		align-items: stretch;
		gap: 0.5rem;
	}
	.account > #sidebar-close {
		width: 2.5rem;
		height: auto;
		min-height: var(--target);
		border: 1px solid var(--line-2);
		border-radius: 0.5625rem;
	}
	.account > :global(:first-child) {
		flex: 1;
		min-width: 0;
	}
	.menu-foot :global(.self) {
		justify-content: center;
		padding: 0 0.25rem;
		text-align: center;
	}
	/* Closed: the menu is one low panel above the page, with the areas as tabs. */
	.folded {
		flex-direction: column;
	}
	.folded .menu {
		flex-direction: row;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 1.25rem;
		width: auto;
		padding: 0.3125rem 0.5rem;
	}
	.folded .brand {
		flex: none;
	}
	.folded .menu-foot {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		margin: 0 0 0 auto;
		padding: 0;
		border: 0;
	}
	.areas,
	nav.sub {
		display: flex;
		flex-wrap: wrap;
		gap: 0 1.25rem;
	}
	/* The open area and the open page have a line under them, and the text colour. */
	.areas a,
	nav.sub a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		border-bottom: 2px solid transparent;
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	.areas a:hover,
	nav.sub a:hover,
	.areas a[aria-current],
	nav.sub a[aria-current] {
		color: var(--text);
	}
	.areas a[aria-current],
	nav.sub a[aria-current] {
		border-bottom-color: var(--text);
	}
	.update {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
	}
	/* A dot beside the word "Update": the word says it, the colour only helps the eye. */
	.new {
		width: 0;
		height: 0;
		flex: none;
		border: 0.25rem solid var(--ok);
		border-radius: 50%;
	}
	.extra {
		margin-top: 0.75rem;
	}
	.extra .update {
		width: 100%;
		justify-content: flex-start;
		padding: 0 0.625rem;
		gap: 0.625rem;
	}
	.col,
	.sheet {
		flex: 1;
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	/* Above the page's panel, on the ground between the panels. */
	.topline {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 1rem;
		min-height: 3rem;
		margin-top: -0.25rem;
		padding: 0.125rem 0.25rem 0.125rem 0.5rem;
	}
	.end {
		margin-left: auto;
	}
	.picker {
		padding: 0.75rem 1.375rem 0;
	}
	/* Two quiet ways out of the panel, side by side and equal. */
	.help {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 0.5rem;
	}
	.help a {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 0.375rem;
		min-width: 0;
		padding: 0 0.25rem;
		border-color: transparent;
		background: none;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 500;
	}
	.help a:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	.out :global(.icon) {
		width: 0.75rem;
		height: 0.75rem;
		color: var(--faint);
	}
	.path-line {
		padding: 0.5rem 1.375rem 0;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	nav.sub {
		padding: 0 1.375rem;
		border-bottom: 1px solid var(--line);
	}
	.page {
		flex: 1;
		width: 100%;
		max-width: 88rem;
		margin: 0 auto;
	}
	main {
		width: 100%;
		min-width: 0;
		padding: 1.125rem 1.375rem 1.5rem;
	}
	.path-line + .page main {
		padding-top: 0.25rem;
	}
	main:focus {
		outline: none;
	}
	.status {
		padding: 0.625rem 1.375rem;
		border-top: 1px solid var(--line);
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
		.shell {
			flex-direction: column;
			gap: 0;
			padding: 0;
		}
		.sheet {
			border: 0;
			border-radius: 0;
		}
		.bar {
			position: sticky;
			top: 0;
			z-index: 10;
			display: flex;
			align-items: center;
			min-height: var(--bar-height);
			background: var(--surface);
			border-bottom: 1px solid var(--line);
			flex-wrap: wrap;
			justify-content: space-between;
			gap: 0 0.75rem;
			padding: 0 0.5rem 0 1rem;
		}
		.bar .brand,
		.drawer-top .brand {
			flex: 1 1 auto;
			padding: 0;
		}
		.tools {
			display: flex;
			align-items: center;
		}
		.bar .icon-only :global(.icon),
		.drawer-top .icon-only :global(.icon) {
			width: 1.25rem;
			height: 1.25rem;
		}
		/* The menu is a sheet over the whole screen. Closed it is display:none, so its links are not in the tab order or
		   the accessibility tree. */
		.drawer {
			display: none;
			position: fixed;
			inset: 0;
			z-index: 20;
			overflow-y: auto;
			overscroll-behavior: contain;
			padding: 0 1rem 1rem;
			background: var(--surface);
		}
		.drawer.open {
			display: flex;
			flex-direction: column;
		}
		.drawer-top {
			position: sticky;
			top: 0;
			z-index: 13;
			display: flex;
			flex: none;
			align-items: center;
			min-height: var(--bar-height);
			margin: 0 -0.5rem 0 0;
			background: var(--surface);
		}
		.drawer-foot {
			display: grid;
			gap: 0.5rem;
			margin-top: auto;
			padding-top: 0.75rem;
			border-top: 1px solid var(--line);
		}
		.drawer > nav {
			margin-bottom: 1rem;
		}
		.group {
			margin: 1rem 0 0.25rem;
			padding: 0 0.625rem;
			color: var(--faint);
			font-size: 0.75rem;
			font-weight: 600;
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
			min-height: 3rem;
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
		/* Roomy rows: the headings of the closed settings groups too. */
		.drawer > nav :global(:is(summary, button)) {
			min-height: 3rem;
		}
		main,
		.path-line + .page main {
			padding: 0.75rem min(1rem, 5vw) 2rem;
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
