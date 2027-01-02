<script lang="ts" generics="Row">
	// Tables (A9): from 900 px up a real <table> with a caption and <th scope>; below,
	// the same rows as stacked cards (each card a list of labelled values). Both are
	// in the DOM; CSS shows one, so each is exposed with the right semantics.
	import { untrack, type Snippet } from 'svelte';

	type Column = { key: string; label: string };
	type Props = {
		caption: string;
		columns: Column[];
		rows: Row[];
		rowKey: (r: Row) => string | number;
		rowLabel: (r: Row) => string;
		/** The third argument is which of the two renderings this is, for a cell that needs an id of its own in each. */
		cell: Snippet<[Row, string, 'table' | 'cards']>;
		empty: string;
		/** The caption stays in the DOM and names the table, but is not drawn (the card's own heading says it). */
		hideCaption?: boolean;
		/** Above the phone switch, show the cards instead of a table that would scroll sideways (its columns hold
		 *  actions that must stay in view). The table is still laid out, hidden, to know when it fits again. */
		cardsWhenTight?: boolean;
		/** One class per column, for a shared fixed width set in the page's own CSS (never an inline style). With it the
		 *  table is laid out fixed: it is never wider than its box, and a long value is cut by the cell's own rule. */
		colClasses?: string[];
	};
	let { caption, columns, rows, rowKey, rowLabel, cell, empty, hideCaption = false, cardsWhenTight = false, colClasses }: Props = $props();

	// One id per instance: the Services page renders a table for every project.
	const uid = $props.id();
	const captionId = `${uid}-cap`;
	const cueId = `${uid}-cue`;

	// The table scrolls inside its own box when it is wider than the content area (the width depends on the system
	// font). The cue shows only while that is true; it is text, so forced colours cannot remove it.
	let overflows = $state(false);
	// With cardsWhenTight the overflowing table is not scrolled but swapped for the cards. It stays in the layout,
	// invisible and out of the accessibility tree (visibility: hidden), across the same width, laid out at its
	// min-content width, so the switch back compares that width with the container's and never the table's own
	// visible size.
	let tight = $state(false);
	// Hysteresis: back to the table only once it fits with this much room to spare, so a page scrollbar that comes
	// or goes with the switch (the cards are taller) cannot flip it back and forth.
	const SLACK = 24;
	// An attachment, so the observer lives exactly as long as the box: the box is not rendered while there are no rows
	// (a fresh install has no tokens), and a mount-time observer would never see it appear or watch a replaced one.
	function watchOverflow(box: HTMLDivElement) {
		const container = box.parentElement as HTMLElement;
		const measure = () => {
			const t = box.querySelector('table');
			const room = container.clientWidth;
			if (cardsWhenTight && t) {
				// shown, the 100 % table is wider than the room only when it overflows; hidden, it is at its min-content
				// width and comes back only with the slack to spare
				tight = tight ? t.offsetWidth > room - SLACK : t.offsetWidth > room + 1;
				overflows = tight;
			} else {
				overflows = box.scrollWidth > box.clientWidth + 1;
			}
		};
		// Never change the layout inside the observer callback: the switch resizes what is observed, and a change made
		// there is reported in the same frame ("ResizeObserver loop completed with undelivered notifications").
		let frame = 0;
		const schedule = () => {
			if (!frame) frame = requestAnimationFrame(() => {
				frame = 0;
				measure();
			});
		};
		// untracked: the attachment must not depend on the state it sets, or each switch would tear it down and rebuild it
		untrack(measure);
		// the system font may arrive after the first measure
		void document.fonts?.ready.then(schedule);
		const ro = new ResizeObserver(schedule);
		ro.observe(container);
		const t = box.querySelector('table');
		if (t) ro.observe(t);
		return () => {
			ro.disconnect();
			if (frame) cancelAnimationFrame(frame);
			overflows = false;
			tight = false;
		};
	}
</script>

{#if rows.length === 0}
	<p class="empty-note">{empty}</p>
{:else}
	<div class={['tables', { tight, dense: cardsWhenTight, fixed: !!colClasses }]}>
	<p class="scroll-cue" id={cueId} hidden={!overflows || cardsWhenTight}>Scroll sideways for more columns</p>
	<!-- A focusable, named group: a keyboard user can scroll it with the arrow keys even when no cell holds a link
	     (the Settings tables). role="group", not "region", so many tables do not each become a landmark. -->
	<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
	<div class="table-wrap" {@attach watchOverflow} tabindex="0" role="group" aria-labelledby={captionId} aria-describedby={overflows && !cardsWhenTight ? cueId : undefined}>
	<table>
		<caption id={captionId} class={{ sr: hideCaption }}>{caption}</caption>
		{#if colClasses}<colgroup>{#each colClasses as c, i (i)}<col class={c} />{/each}</colgroup>{/if}
		<thead>
			<tr>{#each columns as c, i (c.key)}<th scope="col" class={{ first: i === 0 }}>{c.label}</th>{/each}</tr>
		</thead>
		<tbody>
			{#each rows as r (rowKey(r))}
				<tr data-row={rowKey(r)}>
					{#each columns as c, i (c.key)}
						{#if i === 0}<th scope="row">{@render cell(r, c.key, 'table')}</th>{:else}<td>{@render cell(r, c.key, 'table')}</td>{/if}
					{/each}
				</tr>
			{/each}
		</tbody>
	</table>
	</div>
	<ul class="cards" role="list" aria-label={caption}>
		{#each rows as r (rowKey(r))}
			<li data-row={rowKey(r)}>
				<p class="card-title">{@render cell(r, columns[0].key, 'cards')}</p>
				<dl>
					{#each columns.slice(1) as c (c.key)}
						<div><dt>{c.label}</dt><dd>{@render cell(r, c.key, 'cards')}</dd></div>
					{/each}
				</dl>
			</li>
		{/each}
	</ul>
	</div>
{/if}

<style>
	/* The table's minimum content width can be wider than the content area just above the 900 px switch (the side
	   nav takes 15rem), and that width depends on the system font. The table scrolls inside this box, so the page
	   never scrolls sideways at any width. The box is focusable (tabindex 0), so the arrow keys scroll it; focusing a
	   link inside does not scroll it sideways by itself in every browser. */
	.table-wrap {
		overflow-x: auto;
		/* Room for the focus ring of a link in the first or last column, which the scrolling box would cut. */
		margin-inline: -0.375rem;
		padding-inline: 0.375rem;
	}
	.tables {
		position: relative;
	}
	.tight .table-wrap {
		position: absolute;
		inset-inline: 0;
		margin: 0;
		padding: 0;
		block-size: 0;
		overflow: hidden;
		visibility: hidden;
	}
	/* Hidden, the table takes its narrowest width, which is what it needs to come back. */
	.tight table {
		width: min-content;
	}
	/* A table that swaps for the cards rather than scroll keeps tighter cells, so it stays a table at more widths. */
	.dense th,
	.dense td {
		padding-inline: 0.5rem;
	}
	.tight .cards {
		display: grid;
	}
	.fixed table {
		table-layout: fixed;
	}
	.table-wrap:focus-visible {
		outline-offset: -2px;
	}
	.scroll-cue {
		margin: 0 0 0.25rem;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.scroll-cue[hidden] {
		display: none;
	}
	table {
		width: 100%;
		border-collapse: collapse;
		margin: 0 0 1rem;
	}
	caption {
		text-align: left;
		font-weight: 700;
		padding: 0.5rem 0;
	}
	th,
	td {
		text-align: left;
		vertical-align: middle;
		padding: 0.625rem 0.75rem;
		border-bottom: 1px solid var(--line);
		/* Break between words; "anywhere" would also shrink the column's minimum width and split headings mid-word. */
		overflow-wrap: break-word;
	}
	/* A really long name may break anywhere (the page sets class "long-name" above about 16 characters). Short names
	   keep "break-word" so they are never split. Code wraps only where the page put a <wbr> (image references,
	   domains); a code value with no break point keeps its width and the table scrolls inside its own box. */
	th[scope='row'] :global(a.long-name) {
		overflow-wrap: anywhere;
	}
	td :global(code) {
		overflow-wrap: break-word;
	}
	th:first-child,
	td:first-child {
		padding-inline-start: 0;
	}
	th:last-child,
	td:last-child {
		padding-inline-end: 0;
	}
	thead th {
		padding-block: 0 0.5rem;
		border-bottom-color: var(--line-2);
		font-size: 0.8125rem;
	}
	tbody tr:last-child > * {
		border-bottom: 0;
	}
	.cards {
		display: none;
		list-style: none;
		margin: 0 0 1rem;
		padding: 0;
		gap: 0.75rem;
		/* A long value wraps inside its card instead of making every card wider than the page (large text). */
		grid-template-columns: minmax(0, 1fr);
	}
	.cards li {
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		/* the sides do not grow with the text on a small screen */
		padding: 0.75rem min(1rem, 5vw);
		background: var(--surface);
	}
	.card-title {
		margin: 0 0 0.5rem;
		font-weight: 700;
		overflow-wrap: anywhere;
	}
	dl {
		margin: 0;
	}
	dl div {
		/* Label beside value; with large text on a small screen the value goes under its label, so a card never gets wider than the page. */
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.5rem;
		padding: 0.25rem 0;
	}
	dt {
		flex: 0 1 8rem;
		min-width: 0;
		overflow-wrap: anywhere;
		color: var(--muted);
	}
	dd {
		flex: 1 1 4.5rem;
		min-width: 0;
		margin: 0;
		overflow-wrap: anywhere;
	}
	/* A row of buttons takes the whole line: beside the term they would break mid-word at 320 px. */
	dd:has(:global(.actions)) {
		flex-basis: 100%;
	}
	/* Links in a cell are targets of their own: 44 px (plan 0004 step 12). */
	table :global(a),
	.cards :global(a) {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		min-width: var(--target);
	}
	.empty-note {
		margin: 0 0 1rem;
		color: var(--muted);
	}
	/* D6: the one phone breakpoint, just under 900 px (custom properties cannot be used in media queries). */
	@media (max-width: 56.24rem) {
		.table-wrap,
		.scroll-cue {
			display: none;
		}
		.cards {
			display: grid;
		}
	}
</style>
