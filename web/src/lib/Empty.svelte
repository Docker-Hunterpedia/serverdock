<script lang="ts">
	// Nothing here, or no such thing: one centred block inside the page, with an icon, a line and its button.
	import type { Snippet } from 'svelte';
	import Icon, { type NavIcon } from './Icon.svelte';
	let { icon = 'search', testid, children }: { icon?: NavIcon; testid?: string; children: Snippet } = $props();
</script>

<div class="blank" data-testid={testid}>
	<span class="mark" aria-hidden="true"><Icon name={icon} /></span>
	{@render children()}
</div>

<style>
	.blank {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 0.75rem;
		max-width: 34rem;
		margin: 2.5rem auto;
		padding: 0 1rem;
		text-align: center;
	}
	.blank > :global(*) {
		margin: 0;
	}
	.mark {
		display: grid;
		place-items: center;
		width: 2.75rem;
		height: 2.75rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		color: var(--muted);
	}
</style>
