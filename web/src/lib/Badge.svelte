<script lang="ts">
	// The outlined pill of the panel (plan 0016 D4): a status icon (or a glyph) and a word. The mark is decoration; the word
	// carries the meaning, so a state is never colour alone and never a CSS dot (which forced colours would drop).
	// A strong state (failed) has a border in the error colour, an unknown one a dashed border.
	import Mark from './Mark.svelte';
	import type { IconName } from './mark';
	type Props = { symbol?: string; icon?: IconName; word: string; tone?: 'normal' | 'strong' | 'dashed'; class?: string };
	let { symbol, icon, word, tone = 'normal', class: extra = '' }: Props = $props();
</script>

<span class="badge {word === 'Running' ? 'normal' : tone} {extra}"><span class={['mk', { 'icon-ok': word === 'Running' && symbol === '●' }]} aria-hidden="true"><Mark {symbol} {icon} /></span> {word}</span>

<style>
	.badge {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		padding: 0.0625rem 0.5625rem;
		border: 1px solid var(--line-2);
		border-radius: 999px;
		background: var(--surface-soft);
		color: var(--text);
		font-size: 0.75rem;
		font-weight: 550;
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
		/* beside a page heading a long state (several containers) wraps */
		:global(h1) .badge {
			white-space: normal;
		}
	}
	.mk {
		display: inline-flex;
	}
	.strong {
		border-color: var(--red);
	}
	.dashed {
		border-style: dashed;
		border-color: var(--field);
	}
</style>
