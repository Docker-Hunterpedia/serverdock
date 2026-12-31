<script lang="ts">
	// A service state as word plus symbol (the symbol is decoration; the word carries it).
	import Badge from './Badge.svelte';
	import { severalMark, type Instance } from './processes';
	import { stateInfo } from './services';
	let { state, instances, short = false }: { state: string; instances?: Instance[]; short?: boolean } = $props();
	// Several containers: "2 of 3 running" says more than the worst container's state (plan 0043).
	const several = $derived(severalMark(instances, short, state));
	const info = $derived(several ?? stateInfo(state));
	const tone = $derived(several || state === 'restarting' || state === 'exited' || state === 'stop_failed' || state === 'start_failed' ? 'strong' : state === 'unknown' ? 'dashed' : 'normal');
</script>

<Badge symbol={info.symbol} icon={info.icon} word={info.word} {tone} class="state state-{state}" />
