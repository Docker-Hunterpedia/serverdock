<script lang="ts">
	import Badge from './Badge.svelte';
	import { stateWord, type Check } from './uptime';
	let { check }: { check: Pick<Check, 'state' | 'paused'> } = $props();
	const word = $derived(stateWord(check));
</script>

{#if word === 'Up'}<Badge icon="ok" {word} />
{:else if word === 'Down'}<Badge icon="error" {word} tone="strong" />
{:else}<Badge symbol={word === 'Paused' ? '‖' : '?'} {word} tone="dashed" />{/if}
