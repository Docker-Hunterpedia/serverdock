<script lang="ts">
	// A modal dialog for a form (plan 0027 D3): the page puts its own fields and buttons inside. Native <dialog> gives the
	// focus trap and Escape; focus goes back to the control that opened it. On a phone it fills the screen and the row of
	// buttons (class "actions") stays at the bottom. `onclose` runs on every way out (Cancel, Escape, a finished save), so
	// a page can wipe what it holds, such as a private key or a token shown once.
	import { onMount, type Snippet } from 'svelte';
	import { currentOpener, trackOpener } from './opener';
	type Props = { title: string; onclose?: () => void; children: Snippet; wide?: boolean; /** false: Escape does not close it (recovery codes that are not saved yet); the page closes it. */ dismissable?: boolean };
	let { title, onclose, children, wide, dismissable = true }: Props = $props();
	let dialog: HTMLDialogElement | undefined = $state();
	let isOpen = $state(false);
	let opener: HTMLElement | null = null;
	const uid = Math.random().toString(36).slice(2, 8);
	onMount(trackOpener);

	export function open() {
		opener = currentOpener();
		isOpen = true;
		dialog?.showModal();
	}
	export function close() {
		if (dialog?.open) dialog.close();
	}
	export const opened = () => isOpen;
	function closed() {
		isOpen = false;
		onclose?.();
		if (opener?.isConnected) opener.focus();
		opener = null;
	}
</script>

<dialog bind:this={dialog} class="formdlg" class:wide aria-labelledby="dlg-{uid}" onclose={closed} oncancel={(e) => !dismissable && e.preventDefault()}>
	{#if isOpen}
		<h2 id="dlg-{uid}">{title}</h2>
		{@render children()}
	{/if}
</dialog>

<style>
	dialog {
		width: min(34rem, calc(100vw - 2rem));
		max-height: calc(100dvh - 2rem);
		padding: 1.5rem;
		color: var(--text);
		background: var(--surface);
		border: 2px solid var(--field);
		border-radius: 0.75rem;
		overflow-y: auto;
		overflow-wrap: anywhere;
	}
	dialog.wide {
		width: min(44rem, calc(100vw - 2rem));
	}
	dialog::backdrop {
		background: var(--qr-fg);
		opacity: 0.5;
	}
	h2 {
		margin-top: 0;
	}
	dialog :global(.actions) {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	@media (max-width: 56.1875rem) {
		dialog {
			width: 100vw;
			max-width: none;
			height: 100dvh;
			max-height: none;
			margin: 0;
			border-radius: 0;
			border-width: 0;
		}
		dialog :global(.actions) {
			position: sticky;
			bottom: -1.5rem;
			margin: 1rem -1.5rem -1.5rem;
			padding: 0.75rem 1.5rem;
			background: var(--surface);
			border-top: 1px solid var(--line2);
		}
	}
</style>
