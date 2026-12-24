<script lang="ts">
	// ServerDock's records of one name, as it last saw them at Cloudflare.
	import StatusIcon from './StatusIcon.svelte';
	import { recordState, recordText } from './dns';
	import { absolute } from './time';
	type Item = { type: string; name: string; content: string; state: string; detail?: string; proxied?: boolean; checked_at?: string };
	let { records }: { records: Item[] } = $props();
</script>

<ul class="records" role="list" data-testid="dns-records">
	{#each records as r (r.type + r.content)}
		<li>
			<span class="rec">{recordText(r)}{r.proxied ? ', proxied' : ''}</span>
			<span class="state"><StatusIcon name={r.state === 'ok' ? 'ok' : 'warn'} /> {recordState(r.state)}{r.checked_at ? `, seen ${absolute(r.checked_at)}` : ''}</span>
			{#if r.detail}<span class="state">{r.detail}</span>{/if}
		</li>
	{/each}
</ul>

<style>
	.records {
		list-style: none;
		margin: 0 0 0.75rem;
		padding: 0;
		overflow-wrap: anywhere;
	}
	li {
		margin: 0 0 0.5rem;
	}
	.rec,
	.state {
		display: block;
	}
</style>
