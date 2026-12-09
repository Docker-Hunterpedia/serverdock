<script lang="ts">
	// A labelled PEM box with a "Choose file" button that names its target. What is pasted or
	// read from a file lives only in this component's bound value (the page's memory): never in a
	// store, an address, history state or browser storage. The chosen file's name and size are
	// said through the button's aria-describedby (no live region), never its content.
	import { kib } from './domains';

	type Props = {
		id: string;
		label: string;
		hint: string;
		value: string;
		rows?: number;
		error?: string;
		/** The most the file may be, in bytes: a bigger file is not read. */
		maxBytes: number;
		el?: HTMLTextAreaElement;
		/** Called with a message when a file could not be used (too big, unreadable). */
		onproblem?: (message: string) => void;
		/** Called with "Chosen: name, size" once a file was read; the page says it. */
		onchosen?: (text: string) => void;
	};
	let { id, label, hint, value = $bindable(), rows = 8, error, maxBytes, el = $bindable(), onproblem, onchosen }: Props = $props();
	let input: HTMLInputElement | undefined = $state();
	let chosen = $state('');
	const describedBy = $derived([`${id}-hint`, error ? `${id}-error` : ''].filter(Boolean).join(' '));

	export function clear() {
		value = '';
		chosen = '';
		if (el) el.value = '';
	}

	async function read(e: Event) {
		const f = (e.currentTarget as HTMLInputElement).files?.[0];
		if (!f) return;
		if (f.size > maxBytes) {
			chosen = '';
			onproblem?.(`${f.name} is ${kib(f.size)}; at most ${kib(maxBytes)} is allowed. Nothing was read.`);
		} else {
			try {
				value = await f.text();
				chosen = `Chosen: ${f.name}, ${kib(f.size)}`;
				onchosen?.(`${label}: file chosen, ${f.name}, ${kib(f.size)}.`);
			} catch {
				chosen = '';
				onproblem?.(`${f.name} could not be read.`);
			}
		}
		if (input) input.value = ''; // the same file can be chosen again
	}
</script>

<div class="field pem">
	<label for={id}>{label}</label>
	<p id="{id}-hint" class="hint">{hint}</p>
	<textarea
		bind:this={el}
		{id}
		{rows}
		bind:value
		autocomplete="off"
		autocapitalize="none"
		spellcheck="false"
		aria-describedby={describedBy}
		aria-invalid={error ? 'true' : undefined}
	></textarea>
	{#if error}<p id="{id}-error" class="error"><span aria-hidden="true">▲</span> {error}</p>{/if}
	<button type="button" class="filebtn" id="{id}-file" onclick={() => input?.click()} aria-describedby={chosen ? `${id}-chosen` : undefined}>Choose file<span class="sr"> for {label}</span></button>
	<input bind:this={input} type="file" hidden tabindex="-1" aria-label="{label} file" accept=".pem,.crt,.cer,.key,.txt,text/plain,application/x-pem-file" onchange={read} />
	{#if chosen}<span id="{id}-chosen" class="chosen">{chosen}</span>{/if}
</div>

<style>
	textarea {
		display: block;
		width: 100%;
		min-height: calc(var(--target) * 2);
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		font-size: 0.9375rem;
		color: var(--text);
		background: var(--surface);
		border: 2px solid var(--field);
		border-radius: 0.5rem;
		resize: vertical;
	}
	textarea[aria-invalid='true'] {
		border-color: var(--danger);
	}
	.filebtn {
		margin-top: 0.5rem;
	}
	.chosen {
		margin-left: 0.75rem;
		color: var(--muted);
		font-size: 0.9375rem;
	}
</style>
