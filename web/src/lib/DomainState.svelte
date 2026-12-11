<script lang="ts">
	// A domain's HTTPS state as word plus symbol (the symbol is decoration; the word carries it). With `badge` it is the
	// outlined pill of the mockups: a state that needs the admin has a 2 px border, an unknown one a dashed border.
	import Badge from './Badge.svelte';
	import Mark from './Mark.svelte';
	import { stateMark, type Domain } from './domains';
	let { domain, badge = false }: { domain: Pick<Domain, 'state' | 'code' | 'message'>; badge?: boolean } = $props();
	const mark = $derived(stateMark(domain));
	const tone = $derived(domain.state === 'needs_action' || domain.state === 'expired' ? 'strong' : domain.state === 'unknown' ? 'dashed' : 'normal');
</script>

{#if badge}<Badge symbol={mark.symbol} icon={mark.icon} word={mark.word} {tone} />{:else}<span class="dstate"><Mark symbol={mark.symbol} icon={mark.icon} />&nbsp;{mark.word}</span>{/if}

<style>
	.dstate {
		font-weight: 600;
	}
</style>
