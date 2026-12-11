<script lang="ts">
	// One row of the copy table (internal/domains/copy.go): a heading (symbol and state word),
	// what happened and what to do. Every part is rendered as text, never as markup. The
	// symbol is decoration; the words carry the meaning.
	import Mark from './Mark.svelte';
	import { splitHeading, todoText, type DomainMessage } from './domains';
	let { message, label = 'Next step:' }: { message: DomainMessage; label?: string } = $props();
	const head = $derived(splitHeading(message.heading, message.code));
</script>

<div class="msg" data-code={message.code}>
	<p class="mh"><Mark symbol={head.symbol} icon={head.icon} />&nbsp;{head.word}</p>
	{#if message.happened}<p>{message.happened}</p>{/if}
	{#if message.todo}<p><strong>{label}</strong> {todoText(message.todo)}</p>{/if}
</div>

<style>
	/* One finding: a rule above it when it follows another (decoration only; the heading words carry the meaning). */
	.msg {
		border-top: 1px solid var(--line);
		padding: 0.75rem 0;
		max-width: 48rem;
		overflow-wrap: anywhere;
	}
	.msg:first-child {
		border-top: 0;
		padding-top: 0.25rem;
	}
	.msg p {
		margin: 0 0 0.5rem;
	}
	.msg p:last-child {
		margin-bottom: 0;
	}
	.mh {
		font-weight: 700;
	}
</style>
