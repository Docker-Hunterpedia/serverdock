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

<div class="self" data-testid="self-status">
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
		padding: 0.875rem 0.5rem 0.125rem;
		font-size: 0.8125rem;
		color: var(--faint);
	}
	p {
		margin: 0;
	}
	.figures {
		margin: 0.1875rem 0;
		font: 500 0.8125rem var(--mono);
		color: var(--text);
		/* one line: "51 MB RAM · 0.4% CPU" fits the sidebar */
		white-space: nowrap;
	}
</style>
