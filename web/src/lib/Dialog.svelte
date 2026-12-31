<script lang="ts">
	// A modal dialog for a form (plan 0027 D3): the page puts its own fields and buttons inside. Native <dialog> gives the
	// focus trap and Escape; focus goes back to the control that opened it. On a phone it fills the screen and the row of
	// buttons (class "actions") stays at the bottom. `onclose` runs on every way out (Cancel, Escape, a finished save), so
	// a page can wipe what it holds, such as a private key or a token shown once.
	import { onMount, tick, type Snippet } from 'svelte';
	import { currentOpener, giveFocus, trackOpener } from './opener';
	type Props = { title: string; onclose?: () => void; children: Snippet; wide?: boolean; /** false: Escape does not close it (recovery codes that are not saved yet); the page closes it. */ dismissable?: boolean;
		/** The id of the lead paragraph, read after the title when the dialog opens. */ describedby?: string;
		/** For a dialog that is not dismissable: called when Escape or the browser tried to close it and it stayed open (say why). */ onrefuse?: () => void;
		/** For a dialog that is read before it is used: focus goes to its heading, not to the first field. */ headingFirst?: boolean;
		/** Most of the window, for a whole page's form or output (plan 0051 D14). */ large?: boolean };
	let { title, onclose, children, wide, dismissable = true, describedby, onrefuse, headingFirst, large }: Props = $props();
	let finishing = false;
	let dialog: HTMLDialogElement | undefined = $state();
	let isOpen = $state(false);
	let opener: HTMLElement | null = null;
	/** The heading of the card the opener stands in, kept in case the opener goes. */
	let home: HTMLElement | null = null;
	const uid = Math.random().toString(36).slice(2, 8);
	onMount(trackOpener);

	export function open() {
		opener = currentOpener();
		home = opener?.closest('.panel')?.querySelector<HTMLElement>('.panel-head h2') ?? null;
		isOpen = true;
		dialog?.showModal();
		void tick().then(focusFirst);
	}
	/** The children render after showModal(), so focus first sits on the dialog itself: move it to the first field, or the heading. */
	function focusFirst() {
		if (!dialog?.open) return;
		const first = dismissable && !headingFirst ? dialog.querySelector<HTMLElement>('input:not([type=hidden]):not([readonly]):not([disabled]), textarea:not([disabled]), select:not([disabled])') : null;
		(first ?? dialog.querySelector<HTMLElement>('h2'))?.focus();
	}
	export function close() {
		finishing = true;
		if (dialog?.open) {
			dialog.close();
			// Now, not in closed(): the browser reports the close in a later task, and by then the caller may have
			// moved focus on to the result it shows.
			giveBack();
		} else finishing = false;
	}
	function giveBack() {
		if (opener) giveFocus(opener, home);
		opener = null;
	}
	/** With closedby="none" Chromium sends no cancel event, so Escape itself is caught here to say why nothing happened. */
	function refuseEscape(e: KeyboardEvent) {
		// A question asked over this dialog answers its own Escape.
		if (e.key !== 'Escape' || dismissable || (e.target as Element).closest('dialog') !== dialog) return;
		e.preventDefault();
		onrefuse?.();
	}
	export const opened = () => isOpen;
	function closed() {
		// Chromium lets a second Escape through despite preventDefault on "cancel": a dialog that must not close yet comes back.
		if (!dismissable && !finishing) {
			dialog?.showModal();
			void tick().then(focusFirst);
			onrefuse?.();
			return;
		}
		finishing = false;
		isOpen = false;
		onclose?.();
		giveBack(); // Escape
	}
</script>

<dialog bind:this={dialog} class={['formdlg', { wide, large }]} aria-labelledby="dlg-{uid}" aria-describedby={describedby} closedby={dismissable ? undefined : 'none'} onclose={closed} oncancel={(e) => !dismissable && (e.preventDefault(), onrefuse?.())} onkeydown={refuseEscape}>
	{#if isOpen}
		<h2 id="dlg-{uid}" tabindex="-1">{title}</h2>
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
		scroll-padding-bottom: 6rem; /* a focused field or alert is never under the pinned button bar */
	}
	dialog.wide {
		width: min(44rem, calc(100vw - 2rem));
	}
	dialog.large {
		width: min(60rem, calc(100vw - 2rem));
		height: 85dvh;
	}
	dialog::backdrop {
		background: var(--qr-fg);
		opacity: 0.5;
	}
	h2 {
		margin-top: 0;
	}
	h2:focus {
		outline: none;
	}
	dialog :global(.actions) {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	@media (max-width: 56.1875rem) {
		dialog {
			scroll-padding-bottom: 8rem; /* the bar's buttons can take two rows here */
			width: 100vw !important;
			max-width: none;
			height: 100dvh !important;
			max-height: none;
			margin: 0;
			border-radius: 0;
			border-width: 0;
		}
		/* The buttons share one row at 320 px with a wide system font too (Linux's DejaVu Sans is wider than a Mac's): tight
		   side padding on the buttons and the bar. */
		dialog :global(.actions > button) {
			flex: 1 1 auto;
			padding-inline: 0.5rem;
		}
		dialog :global(.actions) {
			position: sticky;
			bottom: -1.5rem;
			margin: 1rem -1.5rem -1.5rem;
			padding: 0.5rem 0.75rem;
			background: var(--surface);
			border-top: 1px solid var(--line-2);
		}
	}
	/* On a very short screen (200 % zoom) a pinned bar would hide much of the form and half cover the control above it. */
	@media (max-width: 56.1875rem) and (max-height: 30rem) {
		dialog {
			scroll-padding-bottom: 1rem;
		}
		dialog :global(.actions) {
			position: static;
		}
	}
</style>
