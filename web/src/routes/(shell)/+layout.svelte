<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, tick } from 'svelte';
	import { logout, signedOutReason } from '../../lib/api';
	import ConfirmDialog from '../../lib/ConfirmDialog.svelte';
	import { guard } from '../../lib/flow.svelte';
	import Icon from '../../lib/Icon.svelte';
	import { bar } from '../../lib/bar.svelte';
	import Logo from '../../lib/Logo.svelte';
	import SelfStatus from '../../lib/SelfStatus.svelte';
	import StateBadge from '../../lib/StateBadge.svelte';
	import ThemeSwitch from '../../lib/ThemeSwitch.svelte';

	let { children } = $props();

	let confirmDialog: ConfirmDialog | undefined = $state();
	let menuOpen = $state(false);
	let menuButton: HTMLButtonElement | undefined = $state();
	let navEl: HTMLElement | undefined = $state();
	let mainEl: HTMLElement | undefined = $state();
	let barEl: HTMLElement | undefined = $state();

	const path = $derived(page.url.pathname);
	const onOverview = $derived(path === '/');
	const onServices = $derived(path.startsWith('/services') || path.startsWith('/compose'));
	const onDatabases = $derived(path.startsWith('/databases'));
	const onDocker = $derived(path.startsWith('/docker'));
	const onSettings = $derived(path.startsWith('/settings'));
	const onShield = $derived(path.startsWith('/shield'));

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

<svelte:window onkeydown={onKeydown} onclick={onWindowClick} />

<a class="skip" href="#main" onclick={skip}>Skip to main content</a>

<ConfirmDialog bind:this={confirmDialog} />

<div class="shell">
	<header class="bar" bind:this={barEl}>
		{#if bar.title}
			<div class="brand"><Logo /><p class="bar-title">{bar.title}</p>{#if bar.state}<span aria-hidden="true"><StateBadge state={bar.state} /></span>{/if}</div>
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
	<nav aria-label="Main">
		<span class="brand side-brand"><Logo /> ServerDock</span>
		<ul>
			<li><a href="/" aria-current={onOverview ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="overview" />Overview</a></li>
			<li><a href="/services" aria-current={onServices ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="services" />Services</a></li>
			<li><a href="/databases" aria-current={onDatabases ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="databases" />Databases</a></li>
			<li><a href="/docker" aria-current={onDocker ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="docker" />Docker</a></li>
			<li><a href="/shield" aria-current={onShield ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="shield" />ShieldDock</a></li>
			<li>
				<a href="/settings/security" aria-current={onSettings ? 'page' : undefined} onclick={() => closeMenu(false)}><Icon name="settings" />Settings</a>
			</li>
			<li class="sep"><button type="button" class="signout" onclick={signOut}><Icon name="signout" />Sign out</button></li>
		</ul>
		<div class="foot"><ThemeSwitch /></div>
	</nav>
		<aside class="status" aria-label="ServerDock status"><SelfStatus {onSignedOut} /></aside>
	</div>

	<main id="main" tabindex="-1" bind:this={mainEl}>
		{@render children()}
	</main>
</div>

<style>
	.shell {
		display: grid;
		grid-template-columns: 14.5rem minmax(0, 1fr);
		grid-template-areas: 'nav main';
		/* The sidebar column reads full height on a tall page: its background and right border sit on the grid track,
		   and the sticky sidebar paints over them. Phones have no column (below). */
		background: linear-gradient(to right, var(--surface-soft) calc(14.5rem - 1px), var(--line) calc(14.5rem - 1px), var(--line) 14.5rem, transparent 14.5rem);
		min-height: 100vh;
		min-height: 100dvh;
	}
	.bar {
		display: none;
	}
	/* The sidebar keeps ServerDock's own figures on screen on every page: sticky, its own scroll (D7). */
	.side {
		grid-area: nav;
		position: sticky;
		top: 0;
		height: 100vh;
		height: 100dvh;
		overflow-y: auto;
		display: flex;
		flex-direction: column;
		background: var(--surface-soft);
		border-right: 1px solid var(--line);
		padding: 1.25rem 0.875rem;
	}
	/* The Main navigation grows to the bottom of the sidebar so the theme switch sits above ServerDock's figures. */
	nav[aria-label='Main'] {
		flex: 1;
		display: flex;
		flex-direction: column;
	}
	.foot {
		margin-top: auto;
		padding: 0.75rem 0 0;
	}
	.status {
		margin-top: 0;
	}
	.brand {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		font-weight: 700;
		font-size: 1.0625rem;
	}
	.side-brand {
		padding: 0.25rem 0.5rem 1.25rem;
		min-height: var(--target);
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 0.125rem;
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
		border-radius: 0.5625rem;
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
		font-weight: 700;
		/* The background alone is faint (about 1.15:1); an inset 3 px bar in the accent marks the current item. */
		box-shadow: inset 3px 0 0 var(--accent-mark);
	}
	/* The separator before Sign out is the border of its list item (a role=presentation item would break the list). */
	.sep {
		border-top: 1px solid var(--line);
		margin-top: 0.5rem;
		padding-top: 0.375rem;
	}
	main {
		grid-area: main;
		padding: 1.75rem 2rem 3rem;
		min-width: 0;
	}
	main:focus {
		outline: none;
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

	/* Forced colours: the current item gets an outline (the background is dropped), and focus keeps its own ring. */
	@media (forced-colors: active) {
		nav a[aria-current='page'] {
			outline: 2px solid CanvasText;
			outline-offset: -2px;
		}
		nav a:focus-visible,
		.signout:focus-visible {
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
			flex: 1 1 0;
			min-width: 0;
		}
		.bar-title {
			margin: 0;
			min-width: 0;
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
			overflow: visible;
			border-right: 0;
			border-bottom: 1px solid var(--field);
		}
		.side.open {
			display: flex;
		}
		.side-brand {
			display: none;
		}
		main {
			padding: 1.125rem 1rem 2.5rem;
		}
	}
</style>
