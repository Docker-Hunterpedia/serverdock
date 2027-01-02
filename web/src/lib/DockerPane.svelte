<script lang="ts" generics="Row">
	import Filters from './Filters.svelte';
	// One tab of the Docker page (plan 0022): a card with the filters, a compact table (cards on
	// a phone) that shows 100 rows at a time, and the honest states: a list that could not be read is "unknown",
	// never an empty table; a list cut at the cap says so.
	import { tick, type Snippet } from 'svelte';
	import { matches, matchesOwner, PAGE_SIZE, type Kind, type Managed, type Owner } from './docker';
	import { useDocker } from './dockerdata.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';

	type Props = {
		id: Kind | 'x';
		/** the tab's name, lower case */
		noun: string;
		columns: { key: string; label: string; phone?: string }[];
		all: Row[];
		info: { total: number; truncated?: boolean; failed?: boolean };
		rowKey: (r: Row) => string;
		text: (r: Row) => (string | undefined)[];
		managed: (r: Row) => Managed;
		cell: Snippet<[Row, string]>;
		/** A row on a phone (ResponsiveTable). */
		phone?: Snippet<[Row]>;
		/** more filters (the State select, Show sizes); `keep` narrows the rows */
		controls?: Snippet;
		/** Set where there are two selects: a phone puts them behind "Filters", with this many of `controls` in use. */
		collapse?: number;
		keep?: (r: Row) => boolean;
		placeholder: string;
		footnote: string;
	};
	let { id, noun, columns, all, info, rowKey, text, managed, cell, phone, controls, collapse, keep, placeholder, footnote }: Props = $props();
	const data = useDocker();

	let q = $state('');
	let owner: Owner = $state('all');
	let shown = $state(PAGE_SIZE);
	const rows = $derived(all.filter((r) => matchesOwner(managed(r), owner) && (keep?.(r) ?? true) && matches(q, ...text(r))));
	$effect(() => {
		void rows.length;
		shown = PAGE_SIZE;
	});
	const visible = $derived(rows.slice(0, shown));

	async function more() {
		const first = rows[shown];
		shown += PAGE_SIZE;
		await tick();
		const els = first ? document.querySelectorAll<HTMLElement>(`[data-row="${CSS.escape(rowKey(first))}"]`) : [];
		for (const el of els) {
			if (el.getClientRects().length > 0) {
				el.tabIndex = -1;
				el.focus();
				break;
			}
		}
	}
</script>

{#snippet picks()}
	<div class="dk-fld"><label for="{id}-owner">Show</label>
		<select id="{id}-owner" bind:value={owner}><option value="all">All</option><option value="sd">ServerDock's</option><option value="foreign">Not ServerDock's</option></select>
	</div>
	{@render controls?.()}
{/snippet}

<section aria-labelledby="{id}-h">
	<h2 id="{id}-h" class="sr">{noun}</h2>
	{#if info.failed}
		{@render data.tabs?.()}
		<p class="unknown" role="alert"><span aria-hidden="true">◌</span> <span><b>Status unknown:</b> could not read the {noun} from Docker. Use Refresh to try again. The list is not shown, because an empty list would say there is nothing.</span></p>
	{:else}
		<div class="toolbar">
			<div class="tabs">{@render data.tabs?.()}</div>
			<div class="dk-fld"><label class="sr" for="{id}-q">Filter</label><input id="{id}-q" type="search" bind:value={q} {placeholder} aria-describedby="{id}-count" /></div>
			{#if collapse === undefined}{@render picks()}{:else}<Filters active={collapse + (owner === 'all' ? 0 : 1)}>{@render picks()}</Filters>{/if}
		</div>
		<p class="count" id="{id}-count" role="status">Showing {Math.min(shown, rows.length)} of {rows.length === all.length ? all.length : `${rows.length} matching`}</p>
		<div class="box"><ResponsiveTable caption={noun} hideCaption {columns} rows={visible} {rowKey} rowLabel={rowKey} {cell} {phone} empty="Nothing matches." cardsWhenTight /></div>
		{#if rows.length > shown}
			<div class="more"><button type="button" onclick={more}>Show {Math.min(PAGE_SIZE, rows.length - shown)} more</button><span>Focus moves to the first new row.</span></div>
		{/if}
		{#if info.truncated}<p class="foot">Showing {noun === 'volumes' || noun === 'networks' ? `the first ${all.length} Docker listed` : `the newest ${all.length}`} of {info.total} {noun}. Filters apply to these only.</p>{/if}
		<p class="foot">{footnote}</p>
	{/if}
</section>

<style>
	.unknown {
		display: flex;
		gap: 0.625rem;
		margin: 0.75rem 0;
		padding: 0.75rem 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.625rem;
		color: var(--muted);
	}
	.toolbar,
	.more {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 0.625rem;
		align-items: center;
	}
	.tabs {
		min-width: 0;
		max-width: 100%;
		margin-right: auto;
	}
	.more {
		color: var(--faint);
		font-size: 0.875rem;
		margin: 0.5rem 0 0;
	}
	.count {
		margin: 0.5rem 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	/* The table is a card of its own; as stacked cards (a phone) each row is one already. */
	.box :global(.table-wrap) {
		margin: 0;
		padding: 0;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	.box :global(.tight .table-wrap) {
		border: 0;
		background: none;
	}
	.box :global(table),
	.box :global(.cards) {
		margin: 0;
	}
	.box :global(caption.sr + thead th) {
		padding-block: 0.4375rem;
	}
	.box :global(th:first-child),
	.box :global(td:first-child) {
		padding-inline-start: 0.75rem;
	}
	.box :global(th:last-child),
	.box :global(td:last-child) {
		padding-inline-end: 0.75rem;
	}
	@media (max-width: 56.24rem) {
		.toolbar > .tabs {
			flex: 1 1 100%;
		}
		.toolbar > :global(.dk-fld) {
			flex: 1 1 100%;
		}
		.toolbar > :global(.dk-fld:nth-child(2)) {
			flex: 1 1 0;
		}
		.toolbar > :global(.dk-fld input),
		.toolbar > :global(.dk-fld select) {
			flex: 1;
			width: 100%;
			inline-size: 100%;
		}
		.box :global(.table-wrap) {
			border: 0;
		}
	}
	.box :global(small) {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.foot {
		margin: 0.625rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
		max-width: 110ch;
	}
	/* A select that stays in view: its label above, the field the full width. */
	@media (max-width: 56.24rem) {
		.toolbar > :global(.dk-fld:has(select)) {
			flex-direction: column;
			align-items: stretch;
		}
	}
	/* The lines of a phone stand in a card, like every other list. */
	@media (max-width: 56.24rem) {
		.box :global(.lines) {
			padding: 0 0.875rem;
			border: 1px solid var(--line);
			border-radius: 0.75rem;
			background: var(--surface);
		}
		.box :global(.lines li) {
			padding-block: 0.875rem;
		}
	}
</style>
