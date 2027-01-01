<script lang="ts">
	// The variables as one text, NAME=value on each line, with line numbers and colours. The colours are a copy of the text drawn under
	// a field whose own text is transparent: what is typed, selected, copied and read aloud is the field.
	//
	// A saved secret is a row of dots here: its value is not in the page (services.env_get does not return it). The lock beside a line
	// says whether that variable is a secret, and changes it.
	import Icon from './Icon.svelte';
	import { paint, type EnvText, type LineError, type Marks } from './envtext';

	type Props = {
		text: string;
		marks: Marks;
		/** The rows the text stands for (rowsFromText): the page reads them once. */
		read: EnvText;
		idp: string;
		label: string;
		hidden: boolean;
		/** What is wrong, by line. */
		errors: LineError[];
		onedit: () => void;
	};
	let { text = $bindable(), marks = $bindable(), read, idp, label, hidden, errors, onedit }: Props = $props();

	const lines = $derived(paint(text, hidden));
	const byLine = $derived(new Map(read.rows.map((r) => [r.key, r])));
	const bad = $derived(new Set(errors.map((e) => e.line)));
	function mark(name: string, on: boolean) {
		marks = { ...marks, [name]: on };
		onedit();
	}
	/** A phone's keyboard must not "correct" a name or a value. */
	const plain = { spellcheck: false, autocomplete: 'off', autocapitalize: 'none', autocorrect: 'off' } as const;
</script>

<div class={['env', { hide: hidden }]}>
	<div class="in">
		<div class="gutter">
			{#each lines as _, i (i)}
				{const r = $derived(byLine.get(i + 1))}
				<div class={{ bad: bad.has(i + 1) }}>
					<span aria-hidden="true">{i + 1}</span>
					{#if r}<button type="button" class={{ on: r.secret }} aria-pressed={r.secret} aria-label="Secret: {r.name}" title={r.secret ? `${r.name} is a secret: hidden after you save` : `${r.name} is not a secret: anyone who can open this page reads it`} onclick={() => mark(r.name, !r.secret)}><Icon name={r.secret ? 'lock' : 'unlock'} /></button>{/if}
				</div>
			{/each}
		</div>
		<div class="paper">
			<pre aria-hidden="true">{#each lines as l, i (i)}<span class={['l', { bad: bad.has(i + 1) }]}>{#each l as p, n (n)}<span class={p.kind}>{p.text}</span>{/each}{'\n'}</span>{/each}</pre>
			<textarea id="{idp}-text" aria-label={label} bind:value={text} oninput={onedit} {...plain} wrap="off" placeholder="NAME=value" aria-invalid={errors.length ? 'true' : undefined} aria-describedby="{idp}-hint{errors.length ? ` ${idp}-errors` : ''}"></textarea>
		</div>
	</div>
</div>
{#if errors.length}
	<ul id="{idp}-errors" class="errors" role="list">
		{#each errors as e, i (i)}<li class="error">{e.line ? `Line ${e.line}: ` : ''}{e.text}</li>{/each}
	</ul>
{/if}
<p id="{idp}-hint" class="hint">One NAME=value per line; paste a whole .env file if you have one. The lock marks a secret: it is hidden after you save. Lines that start with # are not saved.</p>

<style>
	.env {
		max-height: min(70vh, 40rem);
		min-height: 14rem;
		overflow: auto;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
		margin: 0 0 0.75rem;
	}
	.env:focus-within {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.env:has(button:focus-visible) {
		outline: 0;
	}
	.in {
		display: flex;
		width: max-content;
		min-width: 100%;
		min-height: 14rem;
		font: 0.875rem/1.625rem var(--mono);
	}
	.gutter {
		position: sticky;
		left: 0;
		z-index: 1;
		flex: none;
		padding: 0.5rem 0.25rem 0.5rem 0.5rem;
		background: var(--surface-soft);
		border-right: 1px solid var(--line);
		color: var(--faint);
	}
	.gutter div {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 0.25rem;
		height: 1.625rem;
		padding-right: 1.875rem;
		position: relative;
	}
	.gutter .bad {
		color: var(--red);
		font-weight: 700;
	}
	.gutter button {
		position: absolute;
		right: 0;
		display: grid;
		place-items: center;
		width: 1.625rem;
		min-width: 0;
		height: 1.625rem;
		min-height: 0;
		padding: 0;
		border: 0;
		background: none;
		color: var(--faint);
	}
	.gutter button.on {
		color: var(--text);
	}
	.gutter button:hover {
		background: var(--surface-2);
	}
	.gutter button :global(.icon) {
		width: 0.875rem;
		height: 0.875rem;
	}
	.paper {
		position: relative;
		flex: 1 0 auto;
	}
	pre,
	textarea {
		margin: 0;
		padding: 0.5rem 1.5rem 0.5rem 0.875rem;
		border: 0;
		font: inherit;
		letter-spacing: 0;
		white-space: pre;
		tab-size: 4;
	}
	pre {
		min-width: 100%;
		width: max-content;
		pointer-events: none;
	}
	.l {
		display: block;
		height: 1.625rem;
	}
	.l.bad {
		background: var(--surface-2);
		box-shadow: inset 2px 0 0 var(--red);
	}
	.name {
		color: var(--code-name);
	}
	.value {
		color: var(--code-value);
	}
	.note {
		color: var(--faint);
	}
	.plain {
		color: var(--text);
	}
	textarea {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		resize: none;
		overflow: hidden;
		background: none;
		color: var(--text);
		-webkit-text-fill-color: transparent;
		caret-color: var(--text);
		outline: 0;
	}
	textarea::placeholder {
		color: var(--faint);
		-webkit-text-fill-color: var(--faint);
	}
	.errors {
		list-style: none;
		margin: 0 0 0.75rem;
		padding: 0;
	}
	/* Forced colours paint the field's own text: the copy under it goes, and the hidden values are dots of the browser. */
	@media (forced-colors: active) {
		pre {
			visibility: hidden;
		}
		textarea {
			-webkit-text-fill-color: currentColor;
		}
		.hide textarea {
			-webkit-text-security: disc;
		}
	}
</style>
