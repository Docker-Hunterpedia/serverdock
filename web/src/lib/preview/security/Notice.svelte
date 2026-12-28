<script lang="ts">
	// A bordered line for something to read first: a warning with an icon, or a dashed one when the answer is unknown.
	import type { Snippet } from 'svelte';
	import StatusIcon from '../../StatusIcon.svelte';
	let { unknown = false, children, action }: { unknown?: boolean; children: Snippet; action?: Snippet } = $props();
</script>

<div class="notice" class:unknown>
	<p><StatusIcon name={unknown ? 'info' : 'warn'} /> <span>{@render children()}</span></p>
	{@render action?.()}
</div>

<style>
	.notice {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.unknown {
		border: 1px dashed var(--faint);
	}
	p {
		display: flex;
		gap: 0.5rem;
		margin: 0;
		flex: 1 1 16rem;
	}
	p :global(.status-icon) {
		margin-top: 0.2em;
	}
</style>
