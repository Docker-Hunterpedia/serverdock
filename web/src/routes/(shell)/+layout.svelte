<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, tick, onDestroy } from 'svelte';
	import { logout, setStepUpFallback, signedOutReason } from '../../lib/api';
	import ConfirmDialog from '../../lib/ConfirmDialog.svelte';
	import { guard } from '../../lib/flow.svelte';
	import Icon, { type NavIcon } from '../../lib/Icon.svelte';
	import { bar } from '../../lib/bar.svelte';
	import Logo from '../../lib/Logo.svelte';
	import { closed } from '../../lib/me.svelte';
	import NeedsAdmin from '../../lib/NeedsAdmin.svelte';
	import { confirmThisBrowser, forgetConfirmation } from '../../lib/push';
	import SelfStatus from '../../lib/SelfStatus.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import StepUpDialog from '../../lib/StepUpDialog.svelte';
	import ThemeSwitch from '../../lib/ThemeSwitch.svelte';

	let { children } = $props();

	let confirmDialog: ConfirmDialog | undefined = $state();
	// The code dialog of every page that has none of its own. It is there only while it asks: two on one page would share
	// their ids.
	let stepUp: StepUpDialog | undefined = $state();
	let asking = $state(false);
	onMount(() => {
		setStepUpFallback(async (why, verb) => {
			asking = true;
			await tick();
			try {
				return await stepUp!.ask(why, verb);
			} finally {
				asking = false;
			}
		});
		return () => setStepUpFallback(undefined);
	});
	// The shell is there right after a sign-in (plan 0047): a push subscription in this browser is tied to the new
	// session, and another person's is deleted. A browser without one sends nothing.
	onMount(() => void confirmThisBrowser().catch(() => {}));
	onDestroy(forgetConfirmation);
	let menuOpen = $state(false);
	let menuButton: HTMLButtonElement | undefined = $state();
	let navEl: HTMLElement | undefined = $state();
	let mainEl: HTMLElement | undefined = $state();
	let barEl: HTMLElement | undefined = $state();

	// Desktop: the sidebar can fold to an icon rail. The choice is kept in this browser (localStorage, in try/catch: blocked
	// storage still folds it for this page). Phones ignore it; their menu is the drawer with its own Close button.
	const RAIL_KEY = 'sd-sidebar';
	let rail = $state(false);
	try {
		rail = localStorage.getItem(RAIL_KEY) === 'collapsed';
	} catch {
		/* blocked storage: expanded */
	}
	// The rail only exists from 900 px up; below it the drawer always shows full labels, whatever is stored.
	const DESKTOP = '(min-width: 56.25rem)';
	let wide = $state(matchMedia(DESKTOP).matches);
	const compact = $derived(rail && wide);

	// A visible name for a rail icon on hover and keyboard focus (WCAG 1.4.13): one tooltip, fixed so the sidebar's own
	// scrolling cannot clip it. It stays while the pointer is on it, and Escape dismisses it. The name is already the
	// link's accessible name, so the tooltip is hidden from the accessibility tree.
	let tip: { text: string } | undefined = $state();
	let tipEl: HTMLElement | undefined = $state();
	let tipTimer: ReturnType<typeof setTimeout> | undefined;
	function showTip(e: Event) {
		clearTimeout(tipTimer);
		if (!compact) return;
		const el = (e.target as Element | null)?.closest<HTMLElement>('[data-tip]');
		if (!el) return;
		const r = el.getBoundingClientRect();
		tip = { text: el.dataset.tip ?? '' };
		// CSSOM setProperty (not a style attribute), which the CSP allows.
		void tick().then(() => {
			if (!tipEl) return;
			tipEl.style.setProperty('left', `${r.right + 8}px`);
			tipEl.style.setProperty('top', `${r.top + r.height / 2}px`);
		});
	}
	function hideTip(now = false) {
		clearTimeout(tipTimer);
		if (now) tip = undefined;
		else tipTimer = setTimeout(() => (tip = undefined), 120);
	}
	function toggleRail() {
		rail = !rail;
		try {
			if (rail) localStorage.setItem(RAIL_KEY, 'collapsed');
			else localStorage.removeItem(RAIL_KEY);
		} catch {
			/* applied now, not remembered */
		}
	}

	const path = $derived(page.url.pathname);
	// The whole panel in one list, every settings page included, so nothing hides behind a second menu.
	type Item = { href: string; label: string; icon: NavIcon; also?: string[] };
	const NAV: { id: string; title: string; items: Item[] }[] = [
		{ id: 'g-apps', title: 'Apps', items: [
			{ href: '/services', label: 'Services', icon: 'services', also: ['/compose'] },
			{ href: '/databases', label: 'Databases', icon: 'databases' },
			{ href: '/templates', label: 'Templates', icon: 'pkg' },
			{ href: '/changes', label: 'Change requests', icon: 'key' }
		] },
		{ id: 'g-infra', title: 'Infrastructure', items: [
			{ href: '/docker', label: 'Docker', icon: 'docker', also: ['/adopt'] },
			{ href: '/shield', label: 'ShieldDock', icon: 'shield' },
			{ href: '/servers', label: 'Servers', icon: 'servers', also: ['/settings/servers'] }
		] },
		{ id: 'g-settings', title: 'Settings', items: [
			{ href: '/settings', label: 'All settings', icon: 'settings' },
			{ href: '/settings/people', label: 'People', icon: 'people' },
			{ href: '/settings/panel', label: 'Panel address', icon: 'globe' },
			{ href: '/settings/security', label: 'Security', icon: 'lockshield' },
			{ href: '/settings/https', label: 'HTTPS', icon: 'lock' },
			{ href: '/settings/dns', label: 'DNS', icon: 'globe' },
			{ href: '/settings/certificates', label: 'Certificates', icon: 'cert' },
			{ href: '/settings/notifications', label: 'Notifications', icon: 'bell' },
			{ href: '/settings/registries', label: 'Registries', icon: 'pkg' },
			{ href: '/settings/builds', label: 'Builds', icon: 'wrench' },
			{ href: '/settings/backups', label: 'Backups', icon: 'archive', also: ['/settings/maintenance'] },
			{ href: '/settings/updates', label: 'Updates', icon: 'refresh' },
			{ href: '/settings/housekeeping', label: 'Housekeeping', icon: 'disk' }
		] }
	];
	// A member's sidebar leaves out what a member cannot use, and a group with nothing left goes too.
	const groups = $derived(NAV.map((g) => ({ ...g, items: g.items.filter((it) => !closed(it.href)) })).filter((g) => g.items.length > 0));
	const under = (base: string) => path === base || path.startsWith(`${base}/`);
	const isCurrent = (it: Item) => (it.href === '/settings' ? path === '/settings' : [it.href, ...(it.also ?? [])].some(under));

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
		if (e.key === 'Escape' && tip) hideTip(true);
		if (e.key === 'Escape' && menuOpen) {
			e.preventDefault();
			void closeMenu(true);
		}
	}
	function onWindowClick(e: MouseEvent) {
		if (!menuOpen) return;
		const t = e.target as Node | null;
		if (t && (navEl?.contains(t) || menuButton?.contains(t))) return;
		// A click inside a dialog (the sign-out confirmation opens from the menu) is not a click outside the menu.
		if (t instanceof Element && t.closest('dialog')) return;
		menuOpen = false;
	}
	function skip(e: MouseEvent) {
		e.preventDefault();
		mainEl?.focus();
		mainEl?.scrollIntoView();
	}

	async function signOut() {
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
			/* the server clears the cookie even when the audit log is down; go on */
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
			wide = mq.matches;
			if (mq.matches) menuOpen = false;
			else tip = undefined;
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

{#snippet link(it: Item, current: boolean)}
	<li><a href={it.href} aria-current={current ? 'page' : undefined} data-tip={compact ? it.label : undefined} onclick={() => closeMenu(false)}><Icon name={it.icon} /><span class="label">{it.label}</span></a></li>
{/snippet}

<svelte:window onkeydown={onKeydown} onclick={onWindowClick} />

<a class="skip" href="#main" onclick={skip}>Skip to main content</a>

<ConfirmDialog bind:this={confirmDialog} />
{#if asking}<StepUpDialog bind:this={stepUp} />{/if}

<div class="shell" class:rail>
	<header class="bar" bind:this={barEl}>
		{#if bar.title}
			<div class="brand"><Logo /><p class="bar-title">{bar.title}</p>{#if bar.state}<span aria-hidden="true"><StateBadge state={bar.state} instances={bar.instances} short /></span>{/if}</div>
		{:else}
			<span class="brand"><Logo /> ServerDock</span>
		{/if}
		<button
			bind:this={menuButton}
			type="button"
			class="menu-button"
			aria-expanded={menuOpen}
			aria-controls="main-nav"
			onclick={toggleMenu}
		>
			<Icon name={menuOpen ? 'close' : 'menu'} /> Menu
		</button>
	</header>

	<div id="main-nav" class="side" class:open={menuOpen} bind:this={navEl}>
	<!-- svelte-ignore a11y_no_noninteractive_element_interactions (delegation only: shows the rail's tooltip for the focused or hovered control) -->
	<nav aria-label="Main" onpointerover={showTip} onpointerout={() => hideTip()} onfocusin={showTip} onfocusout={() => hideTip(true)}>
		<div class="side-top">
			<span class="brand side-brand"><Logo /><span class="label">ServerDock</span></span>
			<button type="button" class="rail-toggle" aria-expanded={!rail} title={rail ? undefined : 'Collapse sidebar'} data-tip={compact ? 'Expand sidebar' : undefined} onclick={toggleRail}>
				<Icon name={rail ? 'expand' : 'collapse'} /><span class="sr">Sidebar</span>
			</button>
			<button type="button" class="drawer-close" onclick={() => closeMenu(true)}><Icon name="close" /> Close navigation</button>
		</div>
		<div class="links">
			<ul>
				{@render link({ href: '/', label: 'Overview', icon: 'overview' }, path === '/')}
			</ul>
			{#each groups as g (g.id)}
				<p class="group" id={g.id}><span class="label">{g.title}</span></p>
				<ul aria-labelledby={g.id}>
					{#each g.items as it (it.href)}{@render link(it, isCurrent(it))}{/each}
				</ul>
			{/each}
		</div>
		<div class="foot">
			<button type="button" class="signout" data-tip={compact ? 'Sign out' : undefined} onclick={signOut}><Icon name="signout" /><span class="label">Sign out</span></button>
			<ThemeSwitch compact={compact} />
		</div>
	</nav>
		<aside class="status" aria-label="ServerDock status"><SelfStatus {onSignedOut} /></aside>
	</div>
	{#if tip}
		<!-- svelte-ignore a11y_no_static_element_interactions (keeps the tooltip open while the pointer is on it) -->
		<div class="tip" aria-hidden="true" bind:this={tipEl} onpointerenter={() => clearTimeout(tipTimer)} onpointerleave={() => hideTip()}>{tip.text}</div>
	{/if}

	<main id="main" tabindex="-1" bind:this={mainEl}>
		{#if closed(path)}<NeedsAdmin />{:else}
			<!-- Another service, database or project is another page: nothing read or typed for one is shown or sent for the next. -->
			{#key `${JSON.stringify(page.params)}${page.url.searchParams.get('project')}`}{@render children()}{/key}
		{/if}
	</main>
</div>

<style>
	.shell {
		display: grid;
		--side-w: 16rem;
		grid-template-columns: var(--side-w) minmax(0, 1fr);
		grid-template-areas: 'nav main';
		min-height: 100vh;
		min-height: 100dvh;
	}
	.bar {
		display: none;
	}
	/* The sidebar is its own rounded panel: the name on top, the links scroll, and Sign out, the theme and ServerDock's own
	   figures stay in view at the bottom (D7). */
	.side {
		grid-area: nav;
		position: sticky;
		top: 0.5rem;
		margin: 0.5rem 0 0.5rem 0.5rem;
		height: calc(100vh - 1rem);
		height: calc(100dvh - 1rem);
		display: flex;
		flex-direction: column;
		background: var(--surface-soft);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		padding: 0.5rem;
	}
	nav[aria-label='Main'] {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}
	.links {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		scrollbar-width: thin;
		padding: 4px; /* room for the focus ring inside the scroller */
	}
	.foot {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem;
		padding: 0.5rem 0;
		border-top: 1px solid var(--line);
	}
	.foot .signout {
		width: auto;
	}
	.brand {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		font-weight: 650;
		font-size: 1rem;
	}
	.side-brand {
		padding: 0 0.5rem;
		min-height: var(--target);
		min-width: 0;
	}
	.side-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem;
		padding-bottom: 0.25rem;
	}
	.rail-toggle,
	.drawer-close {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
		min-width: var(--target);
		min-height: var(--target);
		padding: 0;
		border: 0;
		border-radius: 0.5625rem;
		background: none;
		color: var(--muted);
		font: inherit;
		cursor: pointer;
	}
	.rail-toggle:hover,
	.drawer-close:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	.drawer-close {
		display: none;
		padding: 0 0.625rem;
		border: 1px solid var(--field);
		color: var(--text);
	}
	.group {
		margin: 0.875rem 0 0.25rem;
		padding: 0 0.625rem;
		font-size: 0.75rem;
		font-weight: 550;
		color: var(--faint);
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 1px;
	}
	nav a,
	.signout {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		width: 100%;
		min-height: var(--target);
		padding: 0 0.625rem;
		border: 0;
		border-radius: 0.5rem;
		background: none;
		color: var(--muted);
		font: inherit;
		font-weight: 500;
		text-align: left;
		text-decoration: none;
		cursor: pointer;
	}
	nav a:hover,
	.signout:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	nav a[aria-current='page'] {
		background: var(--surface-2);
		color: var(--text);
		font-weight: 600;
	}
	main {
		grid-area: main;
		padding: 1.5rem 2rem 3rem;
		min-width: 0;
		width: 100%;
		max-width: 92rem;
	}
	main:focus {
		outline: none;
	}
	/* With a mouse the rows are 32 px, so the whole list fits a laptop screen. */
	@media (min-width: 56.25rem) and (pointer: fine) {
		.links a {
			min-height: 2rem;
		}
		.group {
			margin-top: 0.625rem;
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

	/* The icon rail (desktop only): labels stay in the page for screen readers, drawn off screen; the status panel folds away. */
	@media (min-width: 56.25rem) {
		.shell.rail {
			--side-w: 4.25rem;
		}
		.rail .side {
			padding: 0.5rem 0.375rem;
			overflow-x: hidden;
		}
		.rail .label {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		.rail .side-top,
		.rail .foot {
			flex-direction: column;
			flex-wrap: nowrap;
			align-items: stretch;
			gap: 0.25rem;
		}
		.rail .side-top {
			align-items: center;
		}
		.rail .links {
			scrollbar-width: none;
		}
		.rail nav a,
		.rail .signout {
			justify-content: center;
			padding: 0;
		}
		.rail .group {
			height: 1px;
			margin: 0.75rem 0.5rem;
			padding: 0;
			background: var(--line);
		}
		/* ServerDock's figures stay, compact: RAM and CPU as short lines, the rest only for screen readers (the version is
		   in the tooltip of the block). */
		.rail .status :global(.self) {
			padding: 0.5rem 0 0;
			text-align: center;
		}
		.rail .status :global(.who),
		.rail .status :global(.version) {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		.rail .status :global(.figures) {
			font-size: 0.6875rem;
			overflow-wrap: anywhere;
		}
		.tip {
			position: fixed;
			z-index: 30;
			transform: translateY(-50%);
			padding: 0.375rem 0.625rem;
			border: 1px solid var(--text);
			border-radius: 0.5rem;
			background: var(--surface);
			color: var(--text);
			font-size: 0.875rem;
			font-weight: 600;
			white-space: nowrap;
		}
	}

	/* Forced colours: the current item gets an outline (the background is dropped), and focus keeps its own ring. */
	@media (forced-colors: active) {
		.tip {
			border-color: CanvasText;
		}
		nav a[aria-current='page'] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
		nav a:focus-visible,
		.signout:focus-visible,
		.rail-toggle:focus-visible,
		.drawer-close:focus-visible {
			outline: var(--focus-width) solid Highlight;
			outline-offset: 2px;
		}
	}

	/* D6: the one phone breakpoint, just under 900 px (custom properties cannot be used in media queries). */
	@media (max-width: 56.24rem) {
		.shell {
			background: none;
			grid-template-columns: minmax(0, 1fr);
			grid-template-areas:
				'bar'
				'nav'
				'main';
			grid-template-rows: auto auto 1fr;
		}
		/* The bar wraps when the text is enlarged (a 200 % root font at 320 px), so Menu is never pushed off screen. */
		.bar {
			grid-area: bar;
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			justify-content: space-between;
			gap: 0.25rem 0.75rem;
			position: sticky;
			top: 0;
			z-index: 10;
			min-height: var(--bar-height);
			padding: 0.25rem 0.75rem 0.25rem 1rem;
			background: var(--surface);
			border-bottom: 1px solid var(--line);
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
		.menu-button {
			gap: 0.5rem;
			background: var(--surface);
		}
		/* The menu: the same sidebar element, in the flow under the bar. Closed it is display:none, so its links
		   are not in the tab order or the accessibility tree. Open, the page scrolls to reach all of it. */
		.side {
			display: none;
			position: static;
			height: auto;
			margin: 0;
			overflow: visible;
			border: 0;
			border-bottom: 1px solid var(--field);
			border-radius: 0;
		}
		.side.open {
			display: flex;
		}
		.links {
			overflow: visible;
		}
		.side-brand,
		.rail-toggle {
			display: none;
		}
		.drawer-close {
			display: inline-flex;
		}
		.side-top {
			justify-content: flex-end;
		}
		main {
			padding: 1.125rem min(1rem, 5vw) 2.5rem;
		}
	}
</style>
