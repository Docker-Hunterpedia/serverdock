<script lang="ts">
	// A domain's HTTPS state as word plus symbol (the symbol is decoration; the word carries it).
	import { stateMark, type Domain } from './domains';
	let { domain }: { domain: Pick<Domain, 'state' | 'code' | 'message'> } = $props();
	const mark = $derived(stateMark(domain));
</script>

<span class="dstate"><span aria-hidden="true">{mark.symbol}</span>&nbsp;{mark.word}</span>

<style>
	.dstate {
		font-weight: 600;
	}
</style>
