<script lang="ts">
	// What an action did to the DNS records (plan 0041): the server's own message, and the records it left alone, by name.
	import StatusIcon from './StatusIcon.svelte';
	import { recordText, type RecordResultOut } from './dns';
	let { result }: { result: RecordResultOut } = $props();
</script>

<div class="recres" data-testid="record-result">
	{#if result.message}<p><StatusIcon name={result.done ? 'ok' : 'warn'} /> {result.message}</p>{/if}
	{#if result.left?.length}
		<p>These records stay at Cloudflare, because ServerDock did not make them or somebody changed them. Delete them there by hand:</p>
		<ul>{#each result.left as r (r.type + r.name + r.content)}<li>{recordText(r)}</li>{/each}</ul>
	{/if}
	{#if result.kept?.length}
		<p>These records stay, because a domain uses the name again:</p>
		<ul>{#each result.kept as r (r.type + r.name + r.content)}<li>{recordText(r)}</li>{/each}</ul>
	{/if}
</div>

<style>
	.recres {
		overflow-wrap: anywhere;
		max-width: 44rem;
	}
</style>
