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
		/** Said under the buttons while stale, so that the button says why it does nothing. */
		staleWhy?: string;
		onfix?: () => void;
	};
	let { why, reason, reasonTestid, busy = false, stale = false, staleWhy, onfix }: Props = $props();

	let asked = $state(false);
	let copied = $state('');

	const uid = $props.id();

	// A link to a place on this page moves the focus there too, so that a keyboard goes on from it.
	function toPlace(e: MouseEvent, href: string) {
		const at = href.startsWith('#') ? document.getElementById(href.slice(1)) : null;
		if (!at) return;
		e.preventDefault();
		at.tabIndex = -1;
		at.focus();
	}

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
{#if why.used}<p data-testid="why-used">{why.used}</p>{/if}
{#if why.note}<p data-testid="why-note">{why.note}</p>{/if}
<div class="actions">
	{#if why.fix && onfix}
		<button type="button" class="primary" data-testid="why-fix" onclick={onfix} aria-disabled={busy || stale ? 'true' : undefined} aria-describedby={stale && staleWhy ? `${uid}-stale` : undefined}>{why.fix === 'raise' ? `Raise the limit to ${why.toMB?.toLocaleString('en-US')}\u00a0MB` : 'Deploy again'}</button>
	{/if}
	<button type="button" data-testid="ask-ai" onclick={ask}>Ask your AI</button>
	{#each why.links as l (l.href)}<a href={l.href} onclick={(e) => toPlace(e, l.href)}>{l.label}</a>{/each}
</div>
{#if why.fix && stale && staleWhy}<p id="{uid}-stale" class="hint">{staleWhy}</p>{/if}
<!-- The region is there before its text arrives, so that the text is read out. -->
<p class="copied" role="status">{copied}</p>
{#if asked}
	<figure>
		<figcaption id="{uid}-q">The question, without any log text or secret</figcaption>
		<textarea readonly rows="4" aria-labelledby="{uid}-q" data-testid="why-question" onfocus={(e) => e.currentTarget.select()} value={why.question}></textarea>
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
	textarea {
		box-sizing: border-box;
		width: 100%;
		field-sizing: content;
		resize: vertical;
		font: inherit;
		color: inherit;
		margin: 0;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
		overflow-wrap: anywhere;
	}
</style>
