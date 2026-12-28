<script lang="ts">
	// The slim line every preview page carries, with the switches that show the other outcomes.
	import type { Snippet } from 'svelte';
	import { firewall } from './firewall.svelte';
	import { preview } from './flags.svelte';
	let { failure = true, children }: { failure?: boolean; children?: Snippet } = $props();
</script>

<div class="pv">
	<p>Preview: example data, nothing runs</p>
	{@render children?.()}
	{#if firewall.before && firewall.left > 5}<button type="button" class="link" onclick={() => (firewall.left = 5)}>Shorten the countdown</button>{/if}
	{#if failure}<button type="button" class="link" aria-pressed={preview.fail} onclick={() => (preview.fail = !preview.fail)}>{preview.fail ? 'Failure is on: show success' : 'Show the failure'}</button>{/if}
</div>

<style>
	.pv {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0 1rem;
		margin: 0 0 1.125rem;
		padding: 0 0.75rem;
		border: 1px dashed var(--line-2);
		border-radius: 0.625rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	p {
		margin: 0;
		margin-right: auto;
		padding: 0.5rem 0;
	}
	.pv :global(button.link) {
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 500;
	}
</style>
