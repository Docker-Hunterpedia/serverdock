<script lang="ts">
	// The person who is signed in, at the end of the top bar: their name and role, the theme and Sign out.
	import Icon from './Icon.svelte';
	import ThemeSwitch from './ThemeSwitch.svelte';
	import { me } from './me.svelte';

	let { signOut, path }: { signOut: () => void; path: string } = $props();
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
<div class="acc" bind:this={root} onkeydown={keydown} onfocusout={left}>
	<button type="button" class="face" bind:this={button} aria-expanded={open} onclick={() => (open = !open)}><span aria-hidden="true">{(me.username || '?').slice(0, 1).toUpperCase()}</span><span class="sr">Account menu</span></button>
	{#if open}
		<div class="pop">
			<p class="who"><b>{me.username || 'Signed in'}</b><span>{me.role === 'member' ? 'Member' : 'Administrator'}</span></p>
			<a href="/settings/security"><Icon name="lockshield" /> Security</a>
			<a href="/settings/devices"><Icon name="phone" /> Devices</a>
			<div class="theme"><span aria-hidden="true">Theme</span><ThemeSwitch /></div>
			<!-- The menu closes: when the sign-out is not confirmed the page stays, and says so. -->
			<button type="button" class="out" onclick={() => { open = false; button?.focus(); signOut(); }}><Icon name="signout" /> Sign out</button>
		</div>
	{/if}
</div>

<style>
	.acc {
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
	.pop {
		position: absolute;
		top: calc(100% + 0.5rem);
		right: 0;
		z-index: 12;
		width: 17rem;
		padding: 0.375rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	.who {
		display: grid;
		margin: 0 0 0.375rem;
		padding: 0.5rem 0.625rem 0.625rem;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.who span,
	.theme > span {
		color: var(--muted);
	}
	.pop a,
	.out,
	.theme {
		display: flex;
		align-items: center;
		gap: 0.625rem;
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
	.theme {
		justify-content: space-between;
		min-height: 3.25rem;
	}
</style>
