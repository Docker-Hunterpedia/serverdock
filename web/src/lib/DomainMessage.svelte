<script lang="ts">
	// One row of the copy table (internal/domains/copy.go): a heading (symbol and state word),
	// what happened and what to do. Every part is rendered as text, never as markup. The
	// symbol is decoration; the words carry the meaning.
	import { splitHeading, todoText, type DomainMessage } from './domains';
	let { message, label = 'Next step:' }: { message: DomainMessage; label?: string } = $props();
	const head = $derived(splitHeading(message.heading));
</script>

<div class="msg" data-code={message.code}>
	<p class="mh"><span aria-hidden="true">{head.symbol}</span>&nbsp;{head.word}</p>
	{#if message.happened}<p>{message.happened}</p>{/if}
	{#if message.todo}<p><strong>{label}</strong> {todoText(message.todo)}</p>{/if}
</div>

<style>
	.msg {
		border-left: 4px solid var(--border);
		padding: 0.25rem 0 0.25rem 0.75rem;
		margin: 0 0 0.75rem;
		max-width: 48rem;
		overflow-wrap: anywhere;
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
