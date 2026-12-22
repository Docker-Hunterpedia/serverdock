<script lang="ts">
	// Import a .env file into the variables editor (plan 0037): paste or choose a file, see what is new and what changes, then add it to
	// the list. Nothing is saved here, nothing is removed, and the text is forgotten when the dialog closes.
	import Dialog from './Dialog.svelte';
	import { applyImport, looksSecret, parseDotenv, planImport } from './dotenv';
	import type { EnvRow } from './env';

	let { rows, onimport }: { rows: EnvRow[]; onimport: (rows: EnvRow[], message: string) => void } = $props();
	let dialog: Dialog | undefined = $state();
	let text = $state('');
	let fileError = $state('');
	const read = $derived(parseDotenv(text));
	const items = $derived(planImport(rows, read.vars));
	const count = (w: string) => items.filter((i) => i.what === w).length;
	const added = $derived(count('new'));
	const changed = $derived(count('changed') + count('secret'));
	const WORDS = { new: 'New', changed: 'Changes the value', secret: 'Replaces the saved secret', same: 'No change' };

	export const open = () => dialog?.open();
	async function pick(e: Event) {
		const f = (e.currentTarget as HTMLInputElement).files?.[0];
		if (!f) return;
		fileError = f.size > 65536 ? 'This file is larger than 64 KiB, so it is not a .env file ServerDock can use.' : '';
		if (!fileError) text = await f.text();
	}
	function add(e: SubmitEvent) {
		e.preventDefault();
		if (!added && !changed) return;
		onimport(applyImport(rows, items), `${added} added and ${changed} changed. Not saved yet: check the list, then use Save variables.`);
		dialog?.close();
	}
</script>

<Dialog bind:this={dialog} title="Import a .env file" wide onclose={() => ([text, fileError] = ['', ''])}>
	<form novalidate onsubmit={add}>
		<div class="field">
			<label for="imp-text">Paste the file here</label>
			<textarea id="imp-text" rows="7" bind:value={text} spellcheck="false" autocomplete="off" autocapitalize="none" aria-describedby="imp-hint"></textarea>
			<p id="imp-hint" class="hint">One NAME=value per line. Variables that are not in the file stay as they are.</p>
		</div>
		<div class="field">
			<label for="imp-file">Or choose a file</label>
			<input id="imp-file" type="file" onchange={pick} aria-describedby={fileError ? 'imp-file-error' : undefined} />
			{#if fileError}<p id="imp-file-error" class="error" role="alert">{fileError}</p>{/if}
		</div>
		<p role="status">{#if text.trim()}<strong>{added} new, {changed} changed, {count('same')} the same{read.problems.length ? `, ${read.problems.length} left out` : ''}</strong>{/if}</p>
		{#if text.trim()}
			<ul class="rows act" role="list" data-testid="import-preview">
				{#each read.problems as p (p.line)}<li><span class="error">Line {p.line}: {p.text}</span></li>{/each}
				{#each items as i (i.name)}<li><code>{i.name}</code> <span class="st">{WORDS[i.what]}{i.what === 'new' && looksSecret(i.name, i.value) ? ', secret' : ''}</span></li>{/each}
			</ul>
		{/if}
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={added || changed ? undefined : 'true'}>Add to the list</button>
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	textarea {
		display: block;
		margin-bottom: 0.375rem;
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: 0.875rem/1.5 var(--mono);
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	ul {
		margin-bottom: 1rem;
	}
</style>
