<script lang="ts">
	// One value of a row, a key or an item (plan 0047). Always text. What is not the value itself (no value, empty, cut,
	// too large, binary) is said in words, apart from the value. Each value takes its own writing direction.
	import { bytes, type Cell } from './explorer';

	let { cell }: { cell: Cell | null | undefined } = $props();
</script>

{#if !cell}<span class="word">no value (NULL)</span>
{:else if cell.kind === 'large'}<span class="word">too large to show ({bytes(cell.size)})</span>
{:else if cell.kind === 'binary'}<span class="word">binary, {bytes(cell.size)}{cell.size > 32 ? ', the first 32 bytes' : ''}:</span> <code>{cell.text}</code>
{:else if cell.text === '' && !cell.cut}<span class="word">empty text</span>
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
	code {
		overflow-wrap: anywhere;
	}
</style>
