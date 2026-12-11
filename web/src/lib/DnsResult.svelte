<script lang="ts">
	// The result of domains.check: the main message, then any other findings (a wrong
	// certificate served, an Origin certificate on a name that is not proxied). Plain text.
	import DomainMessage from './DomainMessage.svelte';
	import type { DnsCheck } from './domains';
	let { result, extra = '' }: { result: DnsCheck; extra?: string } = $props();
	const others = $derived((result.findings ?? []).filter((f) => f.code !== result.message.code));
</script>

<div class="dns-result" data-testid="dns-result">
	<DomainMessage message={result.message} help={result.provider ?? undefined} />
	{#each others as f (f.code)}<DomainMessage message={f} />{/each}
	{#if extra}<p class="extra">{extra}</p>{/if}
</div>

<style>
	.extra {
		max-width: 48rem;
		margin: 0 0 0.75rem;
		font-weight: 600;
	}
</style>
