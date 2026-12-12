<script lang="ts">
	// A password field (plan 0025 D7): the Field markup plus a Show/Hide button inside the right edge and a Caps Lock hint.
	// The Show button is a real button (aria-pressed, aria-controls, a visible word, 44 px). The Caps Lock hint is read from the
	// key events' modifier state while the field has focus; it is described, and a polite status region that is empty until Caps Lock is on (a region must exist before its text changes).
	// A page calls hide() after a submit or a failure: the password is never left showing. Nothing here logs or stores a value.
	import type { HTMLInputAttributes } from 'svelte/elements';
	import StatusIcon from './StatusIcon.svelte';

	type Props = {
		id: string;
		label: string;
		value: string;
		autocomplete?: HTMLInputAttributes['autocomplete'];
		hint?: string;
		error?: string;
		/** aria-invalid without a message of its own (a wrong password says so in the summary above). */
		invalid?: boolean;
		describedby?: string;
		el?: HTMLInputElement;
	};
	let { id, label, value = $bindable(), autocomplete, hint, error, invalid = false, describedby: extra, el = $bindable() }: Props = $props();
	let shown = $state(false);
	let caps = $state(false);
	export function hide() {
		shown = false;
	}
	const describedBy = $derived([hint ? `${id}-hint` : '', extra ?? '', `${id}-caps`, error ? `${id}-error` : ''].filter(Boolean).join(' ') || undefined);
	const track = (e: KeyboardEvent) => (caps = e.getModifierState?.('CapsLock') === true);
</script>

<div class="field">
	<label for={id}>{label}</label>
	{#if hint}<p id="{id}-hint" class="hint">{hint}</p>{/if}
	<div class="pw">
		<input
			bind:this={el}
			{id}
			type={shown ? 'text' : 'password'}
			{value}
			oninput={(e) => (value = e.currentTarget.value)}
			onkeydown={track}
			onkeyup={track}
			onblur={() => (caps = false)}
			{autocomplete}
			spellcheck="false"
			autocapitalize="none"
			aria-describedby={describedBy}
			aria-invalid={error || invalid ? 'true' : undefined}
		/>
		<button type="button" class="toggle" aria-pressed={shown} aria-controls={id} onclick={() => (shown = !shown)}>Show<span class="sr"> password</span></button>
	</div>
	<p id="{id}-caps" class="caps" role="status">{#if caps}<StatusIcon name="warn" /> Caps Lock is on{/if}</p>
	{#if error}<p id="{id}-error" class="error">{error}</p>{/if}
</div>

<style>
	.pw {
		position: relative;
	}
	.pw input {
		padding-right: 5.5rem;
	}
	.toggle {
		position: absolute;
		top: 0;
		right: 0;
		min-height: var(--target);
		height: 100%;
		min-width: 4.75rem;
		padding: 0 0.75rem;
		border: 0;
		border-left: 1px solid var(--line-2);
		border-radius: 0 0.5625rem 0.5625rem 0;
		background: transparent;
		font-size: 0.84375rem;
	}
	.caps {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		font-weight: 700;
	}
	.caps:empty {
		margin: 0;
	}
</style>
