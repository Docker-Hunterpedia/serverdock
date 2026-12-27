<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// A confirmation dialog (A8): it names the target and the consequence, has
	// verb-specific buttons, puts default focus on Cancel, closes on Escape, and is a
	// native modal <dialog>, so focus is trapped only inside it and returns to the
	// button that opened it.
	import { closeOnLeave } from './leave';
	import { currentOpener, trackOpener } from './opener';
	import { onMount, tick, type Snippet } from 'svelte';
	// `warnings` are lines that need an icon as well as words (the warning icon); `danger` styles the confirm button as the
	// destructive one (never the primary style), and Cancel keeps the default focus either way.
	// `closeOnly` is a dialog with nothing to confirm: its one button is Close, and it has the focus.
	// `check` is one optional choice, off at first; the page reads it with checked() after a yes.
	// `children` are facts to read first that are more than lines; they are inside the dialog's description.
	type Spec = { title: string; lines: string[]; confirm: string; warnings?: string[]; danger?: boolean; closeOnly?: boolean; check?: { label: string; hint: string } };
	let { children }: { children?: Snippet } = $props();
	let dialog: HTMLDialogElement | undefined = $state();
	let ticked = $state(false);
	export const checked = () => ticked;
	let cancelButton: HTMLButtonElement | undefined = $state();
	let heading: HTMLHeadingElement | undefined = $state();
	let spec: Spec = $state({ title: '', lines: [], confirm: '', warnings: [], danger: false });
	// Unique ids: the shell and the Security page each have an instance.
	const uid = Math.random().toString(36).slice(2, 8);
	let opener: HTMLElement | null = null;
	onMount(trackOpener);
	closeOnLeave(() => finish(false));
	let resolve: ((ok: boolean) => void) | undefined;

	export async function ask(s: Spec): Promise<boolean> {
		finish(false); // an open question is answered "no": its caller must not wait for ever
		opener = currentOpener();
		spec = { warnings: [], danger: false, closeOnly: false, check: undefined, ...s };
		ticked = false;
		await tick(); // the new title and body are in the DOM before the dialog is announced
		const answer = new Promise<boolean>((r) => (resolve = r));
		dialog?.showModal();
		// Cancel is at the end: in a dialog taller than the screen, focusing it would open at the bottom, past what is to be
		// read. Then the heading takes the focus and the dialog starts at the top.
		if (dialog && dialog.scrollHeight > dialog.clientHeight) {
			heading?.focus();
			dialog.scrollTop = 0;
		} else cancelButton?.focus();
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

<!-- The close event comes later than close(): one that arrives after the dialog was opened again is not about it. -->
<dialog bind:this={dialog} aria-labelledby="confirm-title-{uid}" aria-describedby="confirm-body-{uid}" oncancel={(e) => { e.preventDefault(); finish(false); }} onclose={() => !dialog?.open && finish(false)}>
	<h2 id="confirm-title-{uid}" bind:this={heading} tabindex="-1">{spec.title}</h2>
	<div id="confirm-body-{uid}">
		{@render children?.()}
		{#each spec.lines as line, i (i)}<p>{line}</p>{/each}
		{#each spec.warnings ?? [] as w, i (i)}<p class="warn"><StatusIcon name="warn" /> {w}</p>{/each}
	</div>
	{#if spec.check}
		<label class="chk"><input type="checkbox" bind:checked={ticked} aria-describedby="confirm-check-{uid}" /> <span>{spec.check.label}</span></label>
		<p class="hint" id="confirm-check-{uid}">{spec.check.hint}</p>
	{/if}
	<div class="actions">
		<button type="button" bind:this={cancelButton} onclick={() => finish(false)}>{spec.closeOnly ? 'Close' : 'Cancel'}</button>
		{#if !spec.closeOnly}<button type="button" class={spec.danger ? 'danger-confirm' : 'primary'} onclick={() => finish(true)}>{spec.confirm}</button>{/if}
	</div>
</dialog>

<style>
	h2:focus {
		outline: none;
	}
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
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.warn {
		font-weight: 600;
	}
</style>
