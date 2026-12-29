<script lang="ts">
	// On an app's page (plan 0063 D6): the checks whose address is a domain of this app. A card, not a second Uptime page.
	import { onDestroy, onMount } from 'svelte';
	import Card from './Card.svelte';
	import UptimeState from './UptimeState.svelte';
	import { isAdmin } from './me.svelte';
	import { loadErrorMessage } from './services';
	import { listChecks, share, type Check } from './uptime';

	let { service, domain }: { service: string; domain?: string } = $props();
	let checks: Check[] | undefined = $state();
	let error = $state('');
	const ctrl = new AbortController();
	onMount(async () => {
		try {
			checks = ((await listChecks(ctrl.signal)).checks ?? []).filter((c) => c.service === service);
		} catch (e) {
			error = (await loadErrorMessage(e)) ?? '';
		}
	});
	onDestroy(() => ctrl.abort());
</script>

<Card landmark={false} id="c-uptime" title="Uptime" testid="card-uptime">
	{#if error}
		<p class="cardtext">Unknown: could not load the uptime checks. {error}</p>
	{:else if checks === undefined}
		<p class="cardtext">Loading…</p>
	{:else if checks.length}
		<ul class="cardtext" role="list">
			{#each checks as c (c.name)}
				<li><a href="/uptime">{c.name}</a> <UptimeState check={c} /> <span class="small">90 days: {share(c.uptime_90d)}</span></li>
			{/each}
		</ul>
	{:else}
		<p class="cardtext">No check asks this app’s address.
			{#if isAdmin() && domain}<a href="/uptime?add={encodeURIComponent(`https://${domain}`)}">Add an uptime check</a>{/if}
		</p>
	{/if}
</Card>

<style>
	ul {
		list-style: none;
		margin: 0;
	}
	li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		padding: 0.25rem 0;
	}
</style>
