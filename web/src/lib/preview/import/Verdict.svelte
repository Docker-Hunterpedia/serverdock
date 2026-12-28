<script lang="ts">
	// What happens to a service: a mark and a word, never colour alone.
	import StatusIcon from '../../StatusIcon.svelte';
	import { VERDICT_WORD, type Verdict } from './data';
	let { verdict, count }: { verdict: Verdict; count?: number } = $props();
</script>

<span class="v">
	<StatusIcon name={verdict === 'auto' ? 'ok' : verdict === 'need' ? 'warn' : 'error'} />
	{#if count !== undefined}{count} {/if}{count === undefined ? VERDICT_WORD[verdict] : verdict === 'need' && count !== 1 ? 'need you' : verdict === 'auto' && count !== 1 ? 'move by themselves' : VERDICT_WORD[verdict].toLowerCase()}
</span>

<style>
	.v {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 550;
		white-space: nowrap;
	}
</style>
