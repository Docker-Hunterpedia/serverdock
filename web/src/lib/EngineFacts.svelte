<script lang="ts">
	// What a database engine needs on this server, and its licence (plan 0042, C). The texts are the server's.
	import type { EngineOffer } from './databases';
	import StatusIcon from './StatusIcon.svelte';

	let { id, offer, label }: { id: string; offer: EngineOffer; label: string } = $props();
	const licence = $derived(offer.licence.split(/:? (https:\/\/\S+)$/));
</script>

<div {id} class="facts">
	<p>{label} gets a memory limit of {offer.memory_mb} MB.</p>
	<p>Licence: {licence[0]}{#if licence[1]}.{' '}<a href={licence[1]} target="_blank" rel="noopener noreferrer">Read the licence questions (opens a new tab)</a>{/if}</p>
	{#each offer.warnings ?? [] as w (w)}
		<p class="warn"><StatusIcon name="warn" /> {w}</p>
	{/each}
</div>

<style>
	.facts {
		margin-bottom: 1rem;
		overflow-wrap: anywhere;
	}
	.facts p {
		margin: 0.25rem 0;
	}
	.warn {
		font-weight: 600;
	}
</style>
