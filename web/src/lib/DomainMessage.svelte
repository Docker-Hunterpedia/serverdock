<script lang="ts">
	// One row of the copy table (internal/domains/copy.go): a heading (symbol and state word),
	// what happened and what to do. Every part is rendered as text, never as markup. The
	// symbol is decoration; the words carry the meaning.
	import Mark from './Mark.svelte';
	import { splitHeading, todoText, type DomainMessage } from './domains';
	// help: the DNS provider's own page for adding a record (plan 0026 A). The address comes from a fixed table on the
	// server; it is shown only if it is an https address, so a damaged stored result never makes a link of anything else.
	type Help = { name: string; help_url: string };
	let { message, label = 'Next step:', help = undefined }: { message: DomainMessage; label?: string; help?: Help } = $props();
	const helpUrl = $derived(help && help.help_url.startsWith('https://') ? help.help_url : '');
	const head = $derived(splitHeading(message.heading, message.code));
</script>

<div class="msg" data-code={message.code}>
	<p class="mh"><Mark symbol={head.symbol} icon={head.icon} />&nbsp;{head.word}</p>
	{#if message.happened}<p>{message.happened}</p>{/if}
	{#if message.todo}<p><strong>{label}</strong> {todoText(message.todo)}</p>{/if}
	{#if help && helpUrl}
		<p>
			<a class="help" href={helpUrl} target="_blank" rel="noopener noreferrer" aria-label="How to add a record at {help.name} (opens {help.name}'s docs)">How to add a record at {help.name}</a>
		</p>
	{/if}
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
	/* A 44 px target (the mockup's help link). */
	.help {
		display: inline-flex;
		align-items: center;
		min-height: 2.75rem;
		color: var(--text);
		text-decoration: underline;
		text-underline-offset: 3px;
	}
</style>
