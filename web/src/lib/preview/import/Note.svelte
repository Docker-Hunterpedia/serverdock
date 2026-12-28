<script lang="ts">
	// One short message with its mark: ok, warning, error or plain information.
	import type { Snippet } from 'svelte';
	import StatusIcon from '../../StatusIcon.svelte';
	let { tone = 'info', title, children }: { tone?: 'ok' | 'warn' | 'error' | 'info'; title?: string; children: Snippet } = $props();
</script>

<div class="n {tone}">
	<StatusIcon name={tone} />
	<div>
		{#if title}<b>{title}</b>{/if}
		{@render children()}
	</div>
</div>

<style>
	.n {
		display: flex;
		gap: 0.625rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		background: var(--surface-soft);
		overflow-wrap: anywhere;
	}
	.n > :global(.status-icon) {
		margin-top: 0.1875rem;
	}
	.n > div {
		flex: 1;
		min-width: 0;
	}
	.warn {
		border-color: var(--amber);
	}
	.error {
		border-color: var(--red);
		color: var(--text);
		font-weight: 400;
		margin-top: 0;
	}
	b {
		display: block;
	}
	.n :global(p) {
		margin: 0.125rem 0 0;
	}
	.n :global(.actions) {
		margin-top: 0.625rem;
		gap: 0.5rem;
	}
</style>
