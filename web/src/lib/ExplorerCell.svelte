<script lang="ts">
	// One value of a row, a key or an item (plan 0047). Always text. What is not the value itself (no value, empty, cut,
	// too large, binary) is said in words, apart from the value. Each value takes its own writing direction.
	import { bytes, type Cell } from './explorer';

	let { cell }: { cell: Cell | null | undefined } = $props();

	/** A long value has a box of its own that scrolls, so that one value does not make its row screens high. */
	const long = $derived(cell?.kind === 'text' && (cell.text.length > 160 || cell.text.split('\n').length > 6));
</script>

{#if !cell}<span class="word">no value (NULL)</span>
{:else if cell.kind === 'large'}<span class="word">too large to show ({bytes(cell.size)})</span>
{:else if cell.kind === 'binary'}<span class="word">binary, {bytes(cell.size)}{cell.size > 32 ? ', the first 32 bytes' : ''}:</span> <code>{cell.text}</code>
{:else if cell.text === '' && !cell.cut}<span class="word">empty text</span>
{:else if long}<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls is reached by the keyboard) -->
<div class="long" role="group" aria-label="Long value" tabindex="0"><bdi class="value" dir="auto">{cell.text}</bdi></div>{#if cell.cut}{' '}<span class="word">(cut, {bytes(cell.size)} in all)</span>{/if}
{:else}<bdi class="value" dir="auto">{cell.text}</bdi>{#if cell.cut}{' '}<span class="word">(cut, {bytes(cell.size)} in all)</span>{/if}{/if}

<style>
	.word {
		font-style: italic;
		color: var(--muted, inherit);
	}
	.value {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.long {
		max-height: 8em;
		min-width: min(16rem, 55vw);
		overflow: auto;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
