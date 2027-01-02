<script lang="ts">
	// The person who is signed in, at the foot of the menu (or the end of the bar): their name and role, the theme and Sign out.
	import Icon from './Icon.svelte';
	import ThemeSwitch from './ThemeSwitch.svelte';
	import { me } from './me.svelte';

	// row: at the foot of the menu, with the name beside the initial; the panel then opens upward over the menu.
	let { signOut, path, row = false }: { signOut: () => void; path: string; row?: boolean } = $props();
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	$effect(() => {
		void path;
		open = false;
	});
	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		open = false;
		button?.focus();
	}
	const outside = (e: PointerEvent) => {
		if (open && !root?.contains(e.target as Node)) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the controls inside) -->
<div class={['acc', { wide: row }]} bind:this={root} onkeydown={keydown} onfocusout={left}>
	<button type="button" class="face" bind:this={button} aria-expanded={open} onclick={() => (open = !open)}><span class="initial" aria-hidden="true">{(me.username || '?').slice(0, 1).toUpperCase()}</span><span class="sr">Account menu</span>{#if row}<span class="name">{me.username || 'Signed in'}</span><Icon name="more" />{/if}</button>
	{#if open}
		<div class="pop">
			<p class="who"><b>{me.username || 'Signed in'}</b><span>{me.role === 'member' ? 'Member' : 'Administrator'}</span></p>
			<div class="part">
				<a href="/settings/security"><Icon name="lockshield" /> Security</a>
				<a href="/settings/security/sessions"><Icon name="monitor" /> Sessions</a>
				<a href="/settings/devices"><Icon name="phone" /> Devices</a>
			</div>
			<div class="part theme"><Icon name="palette" /><span aria-hidden="true">Theme</span><ThemeSwitch /></div>
			<div class="part">
				<!-- The menu closes: when the sign-out is not confirmed the page stays, and says so. -->
				<button type="button" class="out" onclick={() => { open = false; button?.focus(); signOut(); }}><Icon name="signout" /> Sign out</button>
			</div>
		</div>
	{/if}
</div>

<style>
	.acc {
		position: relative;
	}
	/* At the foot of the menu the panel is as wide as the whole box, also over the button that closes the menu. */
	.acc.wide {
		position: static;
	}
	/* In the phone menu there is no such box: the panel opens from the account itself, or it would be above the screen. */
	:global(.drawer-foot) .acc.wide {
		position: relative;
	}
	.face {
		display: grid;
		place-items: center;
		width: var(--target);
		height: var(--target);
		padding: 0;
		border-radius: 50%;
		font-weight: 650;
	}
	.wide .face {
		display: flex;
		gap: 0.625rem;
		width: 100%;
		height: auto;
		min-height: 2.5rem;
		padding: 0.25rem 0.5rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5625rem;
		background: none;
		text-align: left;
	}
	.wide .face:hover,
	.wide .face[aria-expanded='true'] {
		background: var(--surface-2);
	}
	.wide .initial {
		display: grid;
		place-items: center;
		flex: none;
		width: 1.75rem;
		height: 1.75rem;
		border: 1px solid var(--line-2);
		border-radius: 50%;
		background: var(--surface-2);
		font-size: 0.75rem;
		font-weight: 700;
	}
	.name {
		flex: 1;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.wide .pop {
		top: auto;
		bottom: calc(100% + 0.375rem);
		left: 0;
		right: 0;
		width: auto;
		max-height: 70dvh;
		overflow-y: auto;
	}
	.pop {
		position: absolute;
		top: calc(100% + 0.5rem);
		right: 0;
		z-index: 12;
		width: 17rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.who {
		display: grid;
		margin: 0;
		padding: 0.75rem 0.875rem;
		overflow-wrap: anywhere;
	}
	.who span {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	/* Groups with a line between them, from edge to edge. */
	.part {
		padding: 0.25rem;
		border-top: 1px solid var(--line-2);
	}
	.pop a,
	.out,
	.theme {
		display: flex;
		align-items: center;
		justify-content: flex-start;
		gap: 0.625rem;
	}
	.pop a,
	.out {
		width: 100%;
		min-height: var(--target);
		padding: 0 0.625rem;
		border: 0;
		border-radius: 0.375rem;
		background: none;
		text-align: left;
		text-decoration: none;
		font-weight: 500;
	}
	.pop a:hover,
	.out:hover {
		background: var(--surface-2);
	}
	.pop :global(.icon) {
		flex: none;
		width: 1.125rem;
		height: 1.125rem;
		color: var(--muted);
	}
	.theme {
		padding: 0.375rem 0.625rem 0.375rem 0.875rem;
		font-weight: 500;
	}
	.theme > span {
		flex: 1;
	}
</style>
