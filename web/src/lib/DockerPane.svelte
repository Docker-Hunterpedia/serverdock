<script lang="ts" generics="Row">
	// One tab of the Docker page (plan 0022): a card with the filters, the clean-up bar, a compact table (cards on
	// a phone) that shows 100 rows at a time, and the honest states: a list that could not be read is "unknown",
	// never an empty table; a list cut at the cap says so.
	import { tick, type Snippet } from 'svelte';
	import { matches, matchesOwner, PAGE_SIZE, removesForeign, type Kind, type Managed, type Owner } from './docker';
	import { useDocker } from './dockerdata.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';

	type Props = {
		id: Kind | 'x';
		/** the tab's name, lower case */
		noun: string;
		columns: { key: string; label: string }[];
		all: Row[];
		info: { total: number; truncated?: boolean; failed?: boolean };
		rowKey: (r: Row) => string;
		text: (r: Row) => (string | undefined)[];
		managed: (r: Row) => Managed;
		cell: Snippet<[Row, string]>;
		/** more filters (the State select, Show sizes); `keep` narrows the rows */
		controls?: Snippet;
		keep?: (r: Row) => boolean;
		placeholder: string;
		/** the clean-up bar: how many can be cleaned up (undefined: not known until the preview), and the words */
		count?: number | null;
		review?: string;
		reviewKind?: Kind;
		clean?: string;
		extra?: Snippet;
		footnote: string;
	};
	let { id, noun, columns, all, info, rowKey, text, managed, cell, controls, keep, placeholder, count, review, reviewKind, clean, extra, footnote }: Props = $props();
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
	let btn: HTMLButtonElement | undefined = $state();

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

<section class="panel" aria-labelledby="{id}-h">
	<h2 id="{id}-h" class="sr">{noun}</h2>
	{#if info.failed}
		<p class="unknown" role="alert"><span aria-hidden="true">◌</span> <span><b>Status unknown:</b> could not read the {noun} from Docker. Use Refresh to try again. The list is not shown, because an empty list would say there is nothing.</span></p>
	{:else}
		<div class="toolbar">
			<div class="dk-fld"><label for="{id}-q">Filter</label><input id="{id}-q" type="search" bind:value={q} {placeholder} aria-describedby="{id}-count" /></div>
			<div class="dk-fld"><label for="{id}-owner">Show</label>
				<select id="{id}-owner" bind:value={owner}><option value="all">All</option><option value="sd">ServerDock's</option><option value="foreign">Not ServerDock's</option></select>
			</div>
			{@render controls?.()}
			<p class="count" id="{id}-count" role="status">Showing {Math.min(shown, rows.length)} of {rows.length === all.length ? all.length : `${rows.length} matching`}</p>
		</div>
		{#if review && reviewKind && !removesForeign(data.server, data.inv?.mode)}
			<div class="cleanup"><span><b>Clean up:</b> not offered from the panel on {data.server} in this mode. ServerDock's own unused images there are removed by its daily cleanup, or in <a href="/settings/housekeeping?server={encodeURIComponent(data.server)}">Settings › Housekeeping</a>.</span></div>
		{:else if review && reviewKind}
			<div class="cleanup">
				<span><b>Clean up:</b> {count === 0 ? 'Nothing to clean up here.' : count == null ? `${clean} can be reviewed.` : `${count} ${clean}`}</span>
				{#if count !== 0}<button type="button" bind:this={btn} onclick={() => data.openPrune(reviewKind, btn ?? null)}>{review}{count == null ? '' : ` (${count})`}</button>{/if}
				{#if extra}{@render extra()}{/if}
			</div>
		{/if}
		<ResponsiveTable caption={noun} hideCaption {columns} rows={visible} {rowKey} rowLabel={rowKey} {cell} empty="Nothing matches." cardsWhenTight />
		{#if rows.length > shown}
			<div class="more"><button type="button" onclick={more}>Show {Math.min(PAGE_SIZE, rows.length - shown)} more</button><span>Focus moves to the first new row.</span></div>
		{/if}
		{#if info.truncated}<p class="foot">Showing {noun === 'volumes' || noun === 'networks' ? `the first ${all.length} Docker listed` : `the newest ${all.length}`} of {info.total} {noun}. Filters apply to these only.</p>{/if}
		<p class="foot">{footnote}</p>
	{/if}
</section>

<style>
	.panel {
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.875rem;
		padding: 0.5rem 1rem 1rem;
	}
	.unknown {
		display: flex;
		gap: 0.625rem;
		margin: 0.75rem 0;
		padding: 0.75rem 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		color: var(--muted);
	}
	.toolbar,
	.cleanup,
	.more {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 1rem;
		align-items: flex-end;
		padding: 0.5rem 0;
	}
	.cleanup {
		align-items: center;
		border-top: 1px solid var(--line);
		color: var(--muted);
	}
	.more {
		align-items: center;
		color: var(--faint);
		font-size: 0.875rem;
	}
	.count {
		margin: 0;
		padding-bottom: 0.75rem;
		color: var(--faint);
		font-size: 0.875rem;
	}
	.foot {
		margin: 0.75rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
		max-width: 110ch;
	}
</style>
