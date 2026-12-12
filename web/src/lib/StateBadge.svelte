<script lang="ts">
	// A service state as word plus symbol (the symbol is decoration; the word carries it).
	import Badge from './Badge.svelte';
	import { stateInfo } from './services';
	let { state }: { state: string } = $props();
	const info = $derived(stateInfo(state));
	const tone = $derived(state === 'restarting' || state === 'exited' ? 'strong' : state === 'unknown' ? 'dashed' : 'normal');
</script>

<Badge symbol={info.symbol} icon={info.icon} word={info.word} {tone} class="state state-{state}" />
