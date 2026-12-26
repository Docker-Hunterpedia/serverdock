<script lang="ts">
	// A port's state: a mark and a word, then the server's reason when there is one (also for an open port).
	import Badge from './Badge.svelte';
	import { portMark } from './ports';
	let { state, reason }: { state: string; reason?: string } = $props();
	const info = $derived(portMark(state));
</script>

<Badge symbol={info.symbol} icon={info.icon} word={info.word} tone={state === 'open' ? 'normal' : state === 'unknown' ? 'dashed' : 'strong'} />{#if reason}<span class="small">{' '}<bdi>{reason}</bdi></span>{/if}
