<script lang="ts">
	// The outlined pill of the panel (plan 0016 D4): a status icon (or a glyph) and a word. The mark is decoration; the word
	// carries the meaning, so a state is never colour alone and never a CSS dot (which forced colours would drop).
	// A strong state (failed) has a 2 px border, an unknown one a dashed border.
	import Mark from './Mark.svelte';
	import type { IconName } from './mark';
	type Props = { symbol?: string; icon?: IconName; word: string; tone?: 'normal' | 'strong' | 'dashed'; class?: string };
	let { symbol, icon, word, tone = 'normal', class: extra = '' }: Props = $props();
</script>

<span class="badge {tone} {extra}" class:run={word === 'Running' && symbol === '●'}><Mark {symbol} {icon} /> {word}</span>

<style>
	.badge {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		padding: 0.125rem 0.625rem;
		border: 1px solid var(--text);
		border-radius: 999px;
		background: var(--surface);
		color: var(--text);
		font-size: 0.8125rem;
		font-weight: 600;
		line-height: 1.4;
		/* a long word such as "Failed · app not safe" wraps inside the pill on a narrow screen rather than overflow */
		max-width: 100%;
		/* never inside a word ("Runni / ng" in a narrow table cell); only between words */
		overflow-wrap: normal;
		word-break: normal;
	}
	/* D6: from the desktop layout up a pill never wraps; on a phone a long word wraps inside it rather than push the page sideways. */
	@media (min-width: 56.25rem) {
		.badge {
			white-space: nowrap;
		}
	}
	/* The Running dot is the accent (deep green on light): the word beside it still carries the meaning. */
	.run :global([aria-hidden='true']) {
		color: var(--accent-mark);
	}
	.strong {
		border-width: 2px;
	}
	.dashed {
		border-style: dashed;
	}
</style>
