<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// A confirmation dialog (A8): it names the target and the consequence, has
	// verb-specific buttons, puts default focus on Cancel, closes on Escape, and is a
	// native modal <dialog>, so focus is trapped only inside it and returns to the
	// button that opened it.
	import { currentOpener, trackOpener } from './opener';
	import { onMount, tick } from 'svelte';
	// `warnings` are lines that need an icon as well as words (the warning icon); `danger` styles the confirm button as the
	// destructive one (never the primary style), and Cancel keeps the default focus either way.
	// `closeOnly` is a dialog with nothing to confirm: its one button is Close, and it has the focus.
	type Spec = { title: string; lines: string[]; confirm: string; warnings?: string[]; danger?: boolean; closeOnly?: boolean };
	let dialog: HTMLDialogElement | undefined = $state();
	let cancelButton: HTMLButtonElement | undefined = $state();
	let spec: Spec = $state({ title: '', lines: [], confirm: '', warnings: [], danger: false });
	// Unique ids: the shell and the Security page each have an instance.
	const uid = Math.random().toString(36).slice(2, 8);
	let opener: HTMLElement | null = null;
	onMount(trackOpener);
	let resolve: ((ok: boolean) => void) | undefined;

	export async function ask(s: Spec): Promise<boolean> {
		opener = currentOpener();
		spec = { warnings: [], danger: false, closeOnly: false, ...s };
		await tick(); // the new title and body are in the DOM before the dialog is announced
		const answer = new Promise<boolean>((r) => (resolve = r));
		dialog?.showModal();
		cancelButton?.focus();
		return answer;
	}
	/** Closes the dialog as if Cancel was chosen (the page navigated away). */
	export function close() {
		finish(false);
	}
	function finish(ok: boolean) {
		const r = resolve;
		resolve = undefined;
		if (dialog?.open) dialog.close();
		if (!r) return; // already finished (close() also fires the close event)
		r(ok);
		const back = opener;
		if (back?.isConnected) {
			back.focus(); // callers may move focus again afterwards
		}
	}
</script>

<dialog bind:this={dialog} aria-labelledby="confirm-title-{uid}" aria-describedby="confirm-body-{uid}" oncancel={(e) => { e.preventDefault(); finish(false); }} onclose={() => finish(false)}>
	<h2 id="confirm-title-{uid}">{spec.title}</h2>
	<div id="confirm-body-{uid}">
		{#each spec.lines as line, i (i)}<p>{line}</p>{/each}
		{#each spec.warnings ?? [] as w, i (i)}<p class="warn"><StatusIcon name="warn" /> {w}</p>{/each}
	</div>
	<div class="actions">
		<button type="button" bind:this={cancelButton} onclick={() => finish(false)}>{spec.closeOnly ? 'Close' : 'Cancel'}</button>
		{#if !spec.closeOnly}<button type="button" class={spec.danger ? 'danger-confirm' : 'primary'} onclick={() => finish(true)}>{spec.confirm}</button>{/if}
	</div>
</dialog>

<style>
	dialog {
		max-width: min(32rem, calc(100vw - 2rem));
		padding: 1.5rem;
		color: var(--text);
		background: var(--surface);
		border: 2px solid var(--field);
		border-radius: 0.75rem;
		overflow-wrap: anywhere; /* an image reference or target has no spaces to wrap at (320 px reflow) */
	}
	dialog::backdrop {
		background: var(--qr-fg);
		opacity: 0.5;
	}
	h2 {
		margin-top: 0;
	}
	.warn {
		font-weight: 600;
	}
</style>
