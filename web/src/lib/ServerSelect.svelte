<script lang="ts">
	// Which server's Docker a page shows (plan 0046 C). Nothing is shown until there is another server.
	import { onDestroy, onMount } from 'svelte';
	import { listServers } from './servers';

	let { value, choose, id }: { value: string; choose: (server: string) => void; id: string } = $props();
	let names: string[] = $state([]);
	const ctrl = new AbortController();
	onMount(() => {
		// A list that cannot be read offers no choice; the page says what it shows.
		listServers(ctrl.signal).then((out) => (names = out.servers.filter((s) => s.kind !== 'local' && s.status !== 'pending' && s.status !== 'revoked').map((s) => s.name)), () => {});
	});
	onDestroy(() => ctrl.abort());
	const all = $derived(value && !names.includes(value) ? [value, ...names] : names);
</script>

{#if all.length}
	<div class="field">
		<label for={id}>Server</label>
		<select {id} {value} onchange={(e) => choose(e.currentTarget.value)}>
			<option value="">This server</option>
			{#each all as n (n)}<option value={n}>{n}</option>{/each}
		</select>
	</div>
{/if}

<style>
	.field {
		max-width: 20rem;
	}
</style>
