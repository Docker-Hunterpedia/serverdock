<script lang="ts" module>
	/** What `run` answers: nothing (done), an error of the field, or a note that only keeps the dialog open. */
	export type FormAnswer = string | { note: string } | undefined;
	export type FormSpec = {
		title: string;
		lines: string[];
		/** Lines that need the warning icon as well as words, after the lines. */
		warnings?: string[];
		label: string;
		value: string;
		hint?: string;
		/** The verb-specific button. */
		confirm: string;
		/** The text that must be typed exactly (a delete); the button stays disabled until it is. */
		match?: string;
		/** Said when the typed text is empty or does not match. */
		invalid?: string;
		/** Said in the status region while the request runs (the dialog stays open and cannot be closed). */
		working?: string;
		/** A hint linked to the confirm button while it is not usable yet. */
		confirmHint?: string;
		/** The destructive confirm: the danger style, never the primary one. */
		danger?: boolean;
		/** A list shown after the lines (the volumes of a service being deleted), with an optional closing line. */
		list?: { heading: string; items: string[]; after?: string };
		/** A checkbox, off at first. Ticked, the title and the confirm button name the heavier consequence and `warning` is said once. */
		check?: { label: string; hint: string; warning: string; confirmChecked: string; titleChecked: string };
		/** A second choice, off at first, that changes neither the title nor the button. */
		option?: { label: string; hint: string };
		/** Lines after the checkbox (what the confirm needs next). */
		after?: string[];
		/** A page that the question offers, after the lines. */
		link?: { href: string; text: string };
		/** The guide of what is asked, beside the buttons. */
		guide?: { href: string; about: string };
	};
</script>

<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// A confirmation dialog with one text field (A8): it names the target and the
	// consequence, has a verb-specific button, puts default focus on Cancel, closes on
	// Escape and gives focus back to the control that opened it. `run` is called with the
	// typed text when the user confirms; it may answer with an error to show here, which
	// keeps the dialog open with the typed text. `{ note }` keeps it open too, for what is not a fault of the field (a
	// code that was not entered): it is said, and the field is not marked.
	import Field from './Field.svelte';
	import GuideLink from './GuideLink.svelte';
	import { closeOnLeave } from './leave';
	import { currentOpener, trackOpener } from './opener';
	import { onMount, tick } from 'svelte';

	let dialog: HTMLDialogElement | undefined = $state();
	let cancelButton: HTMLButtonElement | undefined = $state();
	let heading: HTMLHeadingElement | undefined = $state();
	let field: HTMLInputElement | undefined = $state();
	let spec: FormSpec = $state({ title: '', lines: [], label: '', value: '', confirm: '' });
	let value = $state('');
	let error = $state('');
	let status = $state('');
	/** The status is for everyone to read, not only for screen readers. */
	let shown = $state(false);
	let busy = $state(false);
	let forced = false; // close() was called by the page: the dialog really goes, even mid-request
	const uid = Math.random().toString(36).slice(2, 8);
	let opener: HTMLElement | null = null;
	onMount(trackOpener);
	closeOnLeave(() => close());
	let checked = $state(false);
	let option = $state(false);
	let resolve: ((r: { ok: boolean; value: string; checked: boolean; option: boolean }) => void) | undefined;
	let run: ((value: string) => Promise<FormAnswer>) | undefined;

	const matches = $derived(spec.match === undefined || value.trim() === spec.match);

	/** Closes the dialog as if Cancel was chosen (the page navigated away), even while a request runs. */
	export function close() {
		forced = true;
		finish(false);
	}

	export async function ask(s: FormSpec, onConfirm?: (value: string) => Promise<FormAnswer>): Promise<{ ok: boolean; value: string; checked: boolean; option: boolean }> {
		opener = currentOpener();
		spec = s;
		value = s.value;
		checked = false;
		option = false;
		error = '';
		status = '';
		shown = false;
		busy = false;
		forced = false;
		run = onConfirm;
		await tick();
		const answer = new Promise<{ ok: boolean; value: string; checked: boolean; option: boolean }>((r) => (resolve = r));
		dialog?.showModal();
		// Cancel is at the end: in a dialog taller than the screen, focusing it would open at the bottom, past what is to be
		// read. Then the heading takes the focus and the dialog starts at the top.
		if (dialog && dialog.scrollHeight > dialog.clientHeight) {
			heading?.focus();
			dialog.scrollTop = 0;
		} else cancelButton?.focus();
		return answer;
	}
	function finish(ok: boolean) {
		const r = resolve;
		resolve = undefined;
		if (dialog?.open) dialog.close();
		if (!r) return;
		r({ ok, value: value.trim(), checked, option });
		const back = opener;
		if (back?.isConnected) back.focus(); // callers may move focus again afterwards
	}
	async function complain(msg: string) {
		error = msg;
		status = '';
		shown = false;
		await tick();
		status = msg; // also said in the status region: focus may already be on the field
		field?.focus();
	}
	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const v = value.trim();
		if (!v || !matches) {
			await complain(spec.invalid ?? 'Enter a value.');
			return;
		}
		if (run) {
			busy = true;
			error = '';
			status = spec.working ?? 'Working…';
			shown = false;
			try {
				const msg = await run(v);
				if (msg) {
					// The dialog may have been closed meanwhile (the page moved on): then the
					// caller already routes the error to the page, and there is nothing to show here.
					if (dialog?.open) {
						if (typeof msg === 'string') await complain(msg);
						else {
							shown = true;
							status = msg.note;
						}
					}
					return;
				}
			} finally {
				busy = false;
			}
		}
		finish(true);
	}
</script>

<dialog bind:this={dialog} aria-labelledby="form-title-{uid}" aria-describedby="form-body-{uid}" oncancel={(e) => { e.preventDefault(); if (!busy) finish(false); }} onclose={() => !dialog?.open && (busy && !forced ? dialog?.showModal() : finish(false))}>
	<form onsubmit={submit} novalidate aria-busy={busy}>
		<h2 id="form-title-{uid}" bind:this={heading} tabindex="-1">{checked && spec.check ? spec.check.titleChecked : spec.title}</h2>
		<div id="form-body-{uid}">
			{#each spec.lines as line, i (i)}<p>{line}</p>{/each}
			{#each spec.warnings ?? [] as w, i (i)}<p class="warn"><StatusIcon name="warn" /> {w}</p>{/each}
			{#if spec.link}<p><a href={spec.link.href}>{spec.link.text}</a></p>{/if}
			{#if spec.list}
				<p>{spec.list.heading}</p>
				<ul class="vols">{#each spec.list.items as item, i (i)}<li>{item}</li>{/each}</ul>
				{#if spec.list.after}<p>{spec.list.after}</p>{/if}
			{/if}
			{#if spec.check}
				<label class="chk"><input type="checkbox" bind:checked aria-describedby="form-check-hint-{uid}{checked ? ` form-check-warn-${uid}` : ''}" /> {spec.check.label}</label>
				<p id="form-check-hint-{uid}" class="hint">{spec.check.hint}</p>
				<div role="status" id="form-check-warn-{uid}" class="warnline">{#if checked}<StatusIcon name="warn" /> {spec.check.warning}{/if}</div>
			{/if}
			{#if spec.option}
				<label class="chk"><input type="checkbox" bind:checked={option} aria-describedby="form-option-hint-{uid}" /> {spec.option.label}</label>
				<p id="form-option-hint-{uid}" class="hint">{spec.option.hint}</p>
			{/if}
			{#each spec.after ?? [] as line, i (i)}<p>{line}</p>{/each}
		</div>
		<div role="status" class={shown ? 'note' : 'sr'}>{status}</div>
		<Field id="form-field-{uid}" label={spec.label} bind:value bind:el={field} hint={spec.hint} {error} />
		<div class="actions">
			<button type="button" bind:this={cancelButton} aria-disabled={busy ? 'true' : undefined} onclick={() => !busy && finish(false)}>Cancel</button>
			<button type="submit" class={spec.danger ? 'danger-confirm' : 'primary'} aria-disabled={busy || !matches ? 'true' : undefined} aria-describedby={!matches && spec.confirmHint ? `form-hint-${uid}` : undefined}>{busy ? 'Working…' : checked && spec.check ? spec.check.confirmChecked : spec.confirm}</button>
			{#if spec.guide}<GuideLink {...spec.guide} />{/if}
		</div>
		{#if spec.confirmHint}<p id="form-hint-{uid}" class="hint">{spec.confirmHint}</p>{/if}
	</form>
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
	h2:focus {
		outline: none;
	}
	.vols {
		margin: 0 0 0.75rem;
		padding-left: 1.25rem;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.warnline:not(:empty) {
		font-weight: 600;
		margin: 0 0 0.75rem;
	}
</style>
