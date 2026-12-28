<script lang="ts">
	// What a Compose file changes (plan 0045), from a compose.DiffView. In words, not by colour. Of variables only the
	// names. What could not be compared is said so and never reads as unchanged.
	import StatusIcon from './StatusIcon.svelte';
	import { changeWords, fieldWords, serviceWords, type DiffField, type DiffService, type DiffView } from './composeDiff';

	let { diff }: { diff: DiffView } = $props();

	/** More than this of a list is folded away, with its count. Nothing that gives new access to the server is. */
	const SERVICES = 8;
	const VARIABLES = 5;
	const reaches = (s: DiffService) => s.fields.some((f) => f.host);
	const shown = $derived(diff.services.filter((s, i) => i < SERVICES || reaches(s)));
	const folded = $derived(diff.services.filter((s, i) => i >= SERVICES && !reaches(s)));
	const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`;
	/** A side that is there for this change. */
	const sides = (f: DiffField) => ({ old: f.change !== 'added', new: f.change !== 'removed' });
</script>

{#snippet text(value: string | undefined, hidden: boolean | undefined, cut: boolean | undefined)}
	{#if hidden}not shown: it holds or looks like a secret. Look at the file.
	{:else if value}<code class="brk"><bdi>{value}</bdi></code>{#if cut}{' '}(cut, look at the file){/if}
	{:else}not set{/if}
{/snippet}

{#snippet field(f: DiffField, built: boolean)}
	<li class={{ host: f.host }}>
		<strong class="brk">{fieldWords(f)}</strong>: {changeWords(f)}
		{#if f.host}<span class="mark"><StatusIcon name="warn" /> New access to the server: production gets this.</span>{/if}
		{#if f.depends_on_variable}
			<span class="detail">It depends on a variable that is not there.{f.change === 'not_compared' ? ' What the file would be refused for here was not looked at.' : ''}</span>
		{/if}
		{#if f.field === 'env'}
			{#if f.change === 'changed'}<span class="detail">The value differs (not shown).</span>{/if}
		{:else if f.depends_on_variable}
			{#if f.old || f.old_hidden}<span class="detail">Before: {@render text(f.old, f.old_hidden, f.old_cut)}</span>{/if}
			<span class="detail">As written in the file: {@render text(f.new, f.new_hidden, f.new_cut)}</span>
		{:else if f.change === 'not_compared'}
			<span class="detail">{built && f.field === 'image' ? 'The name given to what is built.' : 'ServerDock cannot say whether it differs. Look at the file.'}</span>
			{#if f.old || f.old_hidden}<span class="detail">Before: {@render text(f.old, f.old_hidden, f.old_cut)}</span>{/if}
			{#if f.new || f.new_hidden}<span class="detail">In the file: {@render text(f.new, f.new_hidden, f.new_cut)}</span>{/if}
		{:else}
			{#if sides(f).old}<span class="detail">Before: {@render text(f.old, f.old_hidden, f.old_cut)}</span>{/if}
			{#if sides(f).new}<span class="detail">After: {@render text(f.new, f.new_hidden, f.new_cut)}</span>{/if}
			{#if f.unshown}<span class="detail">The two differ in characters or in a part that is not shown. Look at the file.</span>{/if}
		{/if}
	</li>
{/snippet}

{#snippet service(s: DiffService)}
	{const variables = $derived(s.fields.filter((f) => f.field === 'env'))}
	{const others = $derived(s.fields.filter((f) => f.field !== 'env'))}
	{const built = $derived(s.fields.some((f) => f.field === 'source'))}
	<li>
		<p class="brk"><strong><bdi>{s.service}</bdi></strong>: {serviceWords(s)}</p>
		{#if others.length || (variables.length && variables.length <= VARIABLES)}
			<ul class="fields" role="list">
				{#each others as f, i (i)}{@render field(f, built)}{/each}
				{#if variables.length <= VARIABLES}{#each variables as f, i (i)}{@render field(f, built)}{/each}{/if}
			</ul>
		{/if}
		{#if variables.length > VARIABLES}
			<details class="more">
				<summary>{variables.length} variables differ or were not compared</summary>
				<ul class="fields" role="list">{#each variables as f, i (i)}{@render field(f, built)}{/each}</ul>
			</details>
		{/if}
		{#if s.env_cut}<p>Not every variable that differs is listed. Look at the file.</p>{/if}
	</li>
{/snippet}

<div class="diff" data-testid="compose-diff">
	{#if diff.services.length === 0}
		<p>No service is listed as different.</p>
	{:else}
		<ul class="services" role="list">{#each shown as s (s.service)}{@render service(s)}{/each}</ul>
		{#if folded.length}
			<details class="more">
				<summary>{count(folded.length, 'more service')}</summary>
				<ul class="services" role="list">{#each folded as s (s.service)}{@render service(s)}{/each}</ul>
			</details>
		{/if}
	{/if}
	{#if diff.truncated}<p><StatusIcon name="warn" /> There is more than is listed. Look at the file.</p>{/if}
	<p data-testid="never-compared">{diff.never_compared}</p>
	{#if diff.unchanged.length}
		<details class="more">
			<summary>{count(diff.unchanged.length, 'service')} without a difference</summary>
			<p class="brk">{#each diff.unchanged as name, i (name)}{i ? ', ' : ''}<bdi>{name}</bdi>{/each}</p>
		</details>
	{/if}
</div>

<style>
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.services > li {
		border-top: 1px solid var(--field);
		padding-block: 0.5rem;
	}
	.services p {
		margin: 0 0 0.25rem;
	}
	.fields > li {
		margin-bottom: 0.5rem;
		padding-left: 0.5rem;
		border-left: 2px solid transparent;
	}
	/* A frame as well as words and an icon: it stays in forced colours. */
	.fields > li.host {
		border: 2px solid var(--text);
		border-radius: 0.5rem;
		padding: 0.25rem 0.5rem;
	}
	.mark {
		display: block;
		font-weight: 600;
	}
	.detail {
		display: block;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
