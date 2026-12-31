<script lang="ts">
	// ServerDock's own memory and CPU at the bottom of every page (plan 0016 D7). Mounted once, so there is one poller (R5). It polls system.info every 15 s while
	// the page is visible (status.ts) and is not a live region: it updates every 15 s and must not interrupt anyone.
	import { onMount } from 'svelte';
	import { startStatusPolling, type Status } from './status';
	import { sawVersion } from './update.svelte';

	let { onSignedOut }: { onSignedOut: (code: string) => void } = $props();
	let status: Status = $state({ state: 'unknown' });

	onMount(() => {
		const poller = startStatusPolling((s) => {
			status = s;
			if (s.state === 'ok') sawVersion(s.version);
		}, onSignedOut);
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
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.75rem;
		min-height: 2.5rem;
		font-size: 0.75rem;
		color: var(--faint);
	}
	p {
		margin: 0;
	}
	.figures {
		color: var(--muted);
	}
	.version {
		margin-left: auto;
	}
</style>
