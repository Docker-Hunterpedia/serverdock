<script lang="ts">
	// Settings of an app: the way to "Move to another server" (plan 0046 A), only when there is
	// another server or the app is on one.
	import { onDestroy, onMount } from 'svelte';
	import Card from './Card.svelte';
	import { listServers } from './servers';

	let { project, name, server }: { project: string; name: string; server: string } = $props();
	let others = $state(false);
	const ctrl = new AbortController();
	onMount(() => {
		listServers(ctrl.signal).then((out) => (others = out.servers.some((s) => s.kind !== 'local')), () => {});
	});
	onDestroy(() => ctrl.abort());
</script>

{#if others || (server && server !== 'local')}
	<Card id="move" title="Another server" testid="move-section">
		<div class="textrow">
			<p class="note">First it shows what would go along, what stays behind and what blocks it. Nothing changes until you confirm.</p>
			<a class="button" href="/services/{encodeURIComponent(project)}/{encodeURIComponent(name)}/move">Move to another server…</a>
		</div>
	</Card>
{/if}
