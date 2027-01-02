<script lang="ts">
	// One entry of a list on a phone, always the same shape: the name with its state and "⋯" at the end; the facts as one
	// muted sentence; a short note only when there is something to say. A link in the name covers the whole line.
	// ResponsiveTable puts it in the list item; a list of its own does the same inside its <li>.
	import type { Snippet } from 'svelte';
	import MenuButton, { type MenuEntry } from './MenuButton.svelte';

	type Props = {
		/** The name; a link or a button in it opens the entry, from anywhere on the line. */
		name: Snippet;
		/** The state, as a badge. */
		badge?: Snippet;
		/** Actions. One alone is a worded button at the end of the line; two or more are behind "⋯". */
		menu?: MenuEntry[];
		/** What "⋯" is about, for screen readers. */
		about?: string;
		/** Parts of the sentence under the name; an empty one is left out. */
		facts?: (string | false | null | undefined)[];
		/** What follows the sentence and needs markup (a link, a code, a mark): it is part of the same paragraph. */
		more?: Snippet;
		note?: Snippet;
		/** The one thing to do with this entry, as a worded button. */
		action?: Snippet;
	};
	let { name, badge, menu = [], about = '', facts = [], more, note, action }: Props = $props();
	const uid = $props.id();
	const sentence = $derived(facts.filter(Boolean).join(' · '));
	const only = $derived.by(() => {
		const entries = menu.filter((e) => e !== 'separator');
		return entries.length === 1 ? entries[0] : undefined;
	});
</script>

<div class="line">
	<div class="top">
		<div class="name">{@render name()}</div>
		{#if badge}<div class="badge-at">{@render badge()}</div>{/if}
		{#if menu.length && !only}<div class="menu"><MenuButton compact label={about ? `Actions for ${about.replace(/^for /, '')}` : 'Actions'} items={menu} /></div>{/if}
	</div>
	{#if sentence || more || action || only}
		<div class="mid">
			<p class="facts">{sentence}{#if more}{sentence ? ' · ' : ''}{@render more()}{/if}</p>
			{#if action}<div class="do">{@render action()}</div>{/if}
			{#if only}
				<div class="do">
					{#if only.href}
						<a class={['button', 'line-button', { danger: only.danger }]} href={only.href} target={only.external ? '_blank' : undefined} rel={only.external ? 'noopener noreferrer' : undefined}>{only.label}{#if about}<span class="sr">{' '}{about}</span>{/if}</a>
					{:else}
						<button
							type="button"
							class={['line-button', { danger: only.danger }]}
							aria-disabled={only.disabled ? 'true' : undefined}
							title={only.disabled ? only.why : undefined}
							aria-describedby={only.disabled && only.why ? `${uid}-why` : undefined}
							onclick={(e) => {
								e.currentTarget.focus();
								if (!only.disabled) only.onpick?.();
							}}>{only.label}{#if about}<span class="sr">{' '}{about}</span>{/if}</button>
						{#if only.disabled && only.why}<span class="sr" id="{uid}-why">{only.why}</span>{/if}
					{/if}
				</div>
			{/if}
		</div>
	{/if}
	{#if note}<div class="note-line">{@render note()}</div>{/if}
</div>

<style>
	.line {
		position: relative;
		display: grid;
		gap: 0.25rem;
		min-width: 0;
		font-size: 0.9375rem;
		line-height: 1.4;
	}
	.top {
		display: flex;
		/* Large text on the narrowest phone: the state goes under the name, and the page stays its width. */
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		min-width: 0;
	}
	/* Large text on a narrow screen: a state that does not fit beside the name goes under it. A badge never breaks a word. */
	.top:not(:has(.menu)) {
		flex-wrap: wrap;
	}
	.name {
		flex: 1 1 0;
		min-width: 4rem;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		font-weight: 600;
	}
	.name :global(:is(a, button)) {
		color: var(--text);
		font: inherit;
		text-decoration: none;
	}
	.name :global(button) {
		min-width: 0;
		min-height: 0;
		padding: 0;
		border: 0;
		background: none;
	}
	.name :global(:is(a, button))::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.badge-at {
		flex: 0 1 auto;
		min-width: 0;
	}
	/* The button is 44 px and does not make the line taller. */
	.menu {
		position: relative;
		z-index: 1;
		flex: none;
		margin: -0.75rem 0;
	}
	/* Nothing under the "⋯" runs below it. */
	.top:has(.menu) + :is(.mid, .note-line) {
		padding-right: 3.25rem;
	}
	.mid {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.facts,
	.note-line {
		min-width: 0;
		margin: 0;
		color: var(--muted);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.facts {
		flex: 1;
	}
	.note-line {
		color: var(--text);
	}
	.note-line :global(p) {
		margin: 0;
	}
	/* Links in the words and the button stand above the line's own link. */
	.facts :global(a),
	.note-line :global(:is(a, button, details)),
	.do {
		position: relative;
		z-index: 1;
	}
	.do {
		flex: none;
	}
	@media (max-width: 22rem) {
		.mid {
			flex-wrap: wrap;
		}
	}
</style>
