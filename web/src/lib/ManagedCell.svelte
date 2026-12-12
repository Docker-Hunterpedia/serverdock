<script lang="ts">
	// "Managed by" of a Docker object: the services of a ServerDock object link to their page; anything else is a word.
	import { managedWord, type Managed } from './docker';
	let { m }: { m: Managed } = $props();
</script>

{#if m.class === 'serverdock' && m.links?.length}
	ServerDock: {#each m.links as l, i (l.project + '/' + l.service)}{i ? ', ' : ''}<a href="/services/{l.project}/{l.service}">{l.project}/{l.service}</a>{/each}{#if m.more}<small>and {m.more} more</small>{/if}
{:else if m.class === 'serverdock' && m.project}
	ServerDock: project {m.project}
{:else}
	{managedWord(m)}
{/if}
{#if m.class === 'other_install'}<small>Not offered for clean-up</small>{:else if m.class === 'orphan'}<small>Not offered for clean-up</small>{/if}

<style>
	small {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
</style>
