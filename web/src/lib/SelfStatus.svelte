<script lang="ts">
	// ServerDock's own memory and CPU (plan 0016 D7). The shell runs the one poller (status.ts, R5) and puts this at the
	// foot of the menu, or at the end of the page where there is no menu beside it. It is not a live region: the figures
	// change every 15 s and must not interrupt anyone.
	import type { Status } from './status';

	let { status }: { status: Status } = $props();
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
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.5rem;
		min-width: 0;
		font-size: 0.75rem;
		color: var(--faint);
		overflow-wrap: anywhere;
	}
	p {
		margin: 0;
	}
	.figures {
		color: var(--muted);
	}
</style>
