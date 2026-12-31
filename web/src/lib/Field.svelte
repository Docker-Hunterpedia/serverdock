<script lang="ts">
	// One labelled input: a visible label, the input, a hint paragraph under it (never placeholder text)
	// and an error, both linked with aria-describedby.
	import type { HTMLInputAttributes } from 'svelte/elements';

	type Props = {
		id: string;
		label: string;
		value: string;
		type?: string;
		hint?: string;
		error?: string;
		autocomplete?: HTMLInputAttributes['autocomplete'];
		inputmode?: 'numeric' | 'text' | 'decimal';
		maxlength?: number;
		/** For a time: 1 shows the seconds. */
		step?: number;
		readonly?: boolean;
		/** id of a <datalist> of suggestions. */
		list?: string;
		/** Ids of extra paragraphs that describe the field (e.g. an expiry sentence). */
		describedby?: string;
		el?: HTMLInputElement;
		/** A token that is not a password of this site: password managers are told to leave it. */
		noManager?: boolean;
	};
	let { id, label, value = $bindable(), type = 'text', hint, error, autocomplete, inputmode, maxlength, step, readonly, list, describedby: extra, el = $bindable(), noManager = false }: Props = $props();
	const describedBy = $derived([hint ? `${id}-hint` : '', extra ?? '', error ? `${id}-error` : ''].filter(Boolean).join(' ') || undefined);
</script>

<div class="field">
	<label for={id}>{label}</label>
	<input
		bind:this={el}
		{id}
		{type}
		{value}
		oninput={(e) => (value = e.currentTarget.value)}
		autocomplete={noManager ? 'off' : autocomplete}
		data-1p-ignore={noManager ? '' : undefined}
		data-lpignore={noManager ? 'true' : undefined}
		data-bwignore={noManager ? '' : undefined}
		data-form-type={noManager ? 'other' : undefined}
		{inputmode}
		{maxlength}
		{step}
		{readonly}
		{list}
		spellcheck="false"
		autocapitalize="none"
		aria-describedby={describedBy}
		aria-invalid={error ? 'true' : undefined}
	/>
	{#if hint}<p id="{id}-hint" class="hint">{hint}</p>{/if}
	{#if error}<p id="{id}-error" class="error">{error}</p>{/if}
</div>
