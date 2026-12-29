<script lang="ts">
	// What the card "Why it failed" holds (plan 0055), on a deploy and on a build: the plain sentence, the server's own
	// words under it, the fix as a button where there is one, links, and a question for the person's own AI.
	import StatusIcon from './StatusIcon.svelte';
	import { copyText } from './copy';
	import type { Why } from './whyfailed';

	type Props = {
		why: Why;
		/** The server's reason, as a sentence. */
		reason: string;
		reasonTestid: string;
		busy?: boolean;
		stale?: boolean;
		onfix?: () => void;
	};
	let { why, reason, reasonTestid, busy = false, stale = false, onfix }: Props = $props();

	let asked = $state(false);
	let copied = $state('');

	async function ask() {
		asked = true;
		copied = '';
		const ok = await copyText(why.question);
		copied = ok ? 'Copied. Paste it into your AI.' : 'It could not be copied, so select the text below.';
	}
</script>

{#if why.text}
	<p class="why" data-testid="why-sentence"><StatusIcon name="error" /> <span>{why.text}</span></p>
	{#if reason && reason !== why.text}<p class="said" data-testid={reasonTestid}>{reason}</p>{/if}
{:else}
	<p class="why" data-testid={reasonTestid}><StatusIcon name="error" /> <span>{reason}</span></p>
{/if}
{#if why.note}<p data-testid="why-note">{why.note}</p>{/if}
<div class="actions">
	{#if why.fix && onfix}
		<button type="button" class="primary" data-testid="why-fix" onclick={onfix} aria-disabled={busy || stale ? 'true' : undefined}>{why.fix === 'raise' ? `Raise the limit to ${why.toMB?.toLocaleString('en-US')} MB` : 'Deploy again'}</button>
	{/if}
	<button type="button" data-testid="ask-ai" onclick={ask}>Ask your AI</button>
	{#each why.links as l (l.href)}<a href={l.href}>{l.label}</a>{/each}
</div>
{#if asked}
	<!-- The region is there before its text arrives, so that the text is read out. It is made on the first click only: the page has its own status. -->
	<p class="copied" role="status">{copied}</p>
	<figure>
		<figcaption>The question, without any log text or secret</figcaption>
		<blockquote data-testid="why-question">{why.question}</blockquote>
	</figure>
{/if}

<style>
	.why {
		display: flex;
		gap: 0.625rem;
		margin: 0;
		font-size: 1.0625rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.why :global(.status-icon) {
		margin-top: 0.3rem;
		flex: none;
	}
	.why span {
		min-width: 0;
	}
	.said {
		margin: 0.5rem 0 0;
		color: var(--muted);
		overflow-wrap: anywhere;
	}
	.actions {
		margin-top: 0.75rem;
	}
	.actions a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.copied {
		margin: 0;
		color: var(--muted);
	}
	.copied:not(:empty) {
		margin-top: 0.75rem;
	}
	figure {
		margin: 0.75rem 0 0;
		max-width: 46rem;
	}
	figcaption {
		margin: 0 0 0.375rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	blockquote {
		margin: 0;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
		overflow-wrap: anywhere;
	}
</style>
