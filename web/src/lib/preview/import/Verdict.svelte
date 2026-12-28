<script lang="ts">
	// What happens to a service: a mark and a word, never colour alone.
	import StatusIcon from '../../StatusIcon.svelte';
	import { VERDICT_WORD, type Verdict } from './data';
	let { verdict, count }: { verdict: Verdict; count?: number } = $props();
	const SEVERAL: Record<Verdict, string> = { auto: 'move by themselves', need: 'need you', outside: 'stay outside' };
	const text = $derived(count === undefined ? VERDICT_WORD[verdict] : `${count} ${count === 1 ? VERDICT_WORD[verdict].toLowerCase() : SEVERAL[verdict]}`);
</script>

<span class="v">
	<StatusIcon name={verdict === 'auto' ? 'ok' : verdict === 'need' ? 'warn' : 'info'} />
	{text}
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
