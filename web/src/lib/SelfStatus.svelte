<script lang="ts">
	// ServerDock's own memory and CPU at the bottom of the sidebar (plan 0016 D7). Mounted once: on phones the
	// same sidebar element is the menu panel, so there is one poller (R5). It polls system.info every 15 s while
	// the page is visible (status.ts) and is not a live region: it updates every 15 s and must not interrupt anyone.
	import { onMount } from 'svelte';
	import { startStatusPolling, type Status } from './status';

	let { onSignedOut }: { onSignedOut: (code: string) => void } = $props();
	let status: Status = $state({ state: 'unknown' });

	onMount(() => {
		const poller = startStatusPolling((s) => (status = s), onSignedOut);
		return () => poller.stop();
	});
</script>

<div class="self" data-testid="self-status" title={status.state === 'ok' ? `ServerDock ${status.version}` : undefined}>
	<p class="who">ServerDock itself</p>
	{#if status.state === 'ok'}
		<p class="figures">
			{#if status.rssMB === null}RAM <span aria-hidden="true">◌</span> unknown{:else}{status.rssMB.toFixed(0)} MB RAM{/if} ·
			{#if status.cpuPercent === null}CPU <span aria-hidden="true">—</span><span class="sr">not measured yet</span>{:else}{status.cpuPercent.toFixed(1)}% CPU{/if}
		</p>
		<p class="version">{status.version}</p>
	{:else}
		<p class="figures"><span aria-hidden="true">◌</span> unknown</p>
	{/if}
</div>

<style>
	.self {
		border-top: 1px solid var(--line);
		display: grid;
		grid-template-columns: 1fr auto;
		padding: 0.5rem 0.5rem 0.25rem;
		font-size: 0.75rem;
		color: var(--faint);
	}
	p {
		margin: 0;
	}
	.figures {
		grid-row: 2;
		grid-column: 1 / -1;
		margin: 0.125rem 0 0;
		color: var(--muted);
	}
</style>
