<script lang="ts">
	// The selects beside a search box. A wide screen shows them in place. A phone shows one "Filters" button beside the
	// search, with the number of filters that are on, and the selects under it in two columns, their labels above.
	import type { Snippet } from 'svelte';
	import Icon from './Icon.svelte';
	import { screen } from './screen.svelte';

	let { active = 0, children }: { active?: number; children: Snippet } = $props();
	let open = $state(false);
	const uid = $props.id();
</script>

{#if screen.wide}
	{@render children()}
{:else}
	<button type="button" class="more" aria-expanded={open} aria-controls="{uid}-filters" title="Filters" onclick={() => (open = !open)}><Icon name="filter" /><span class="sr">Filters{active ? `, ${active} on` : ''}</span>{#if active}<span class="n" aria-hidden="true">{active}</span>{/if}</button>
	<div class="panel-of-filters" id="{uid}-filters" hidden={!open}>{@render children()}</div>
{/if}

<style>
	.more {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		gap: 0.25rem;
		min-width: var(--target);
		padding: 0 0.625rem;
	}
	.panel-of-filters {
		display: grid;
		flex: 0 0 100%;
		order: 1;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 9rem), 1fr));
		gap: 0.5rem;
		align-items: end;
		min-width: 0;
	}
	.panel-of-filters[hidden] {
		display: none;
	}
	.panel-of-filters > :global(*) {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		gap: 0.25rem;
		min-width: 0;
		margin: 0;
	}
	.panel-of-filters :global(:is(select, input:not([type='checkbox']))) {
		width: 100%;
		min-width: 0;
		inline-size: 100%;
	}
	.panel-of-filters > :global(label.chk),
	.panel-of-filters > :global(.chk) {
		flex-direction: row;
		align-items: center;
	}
</style>
