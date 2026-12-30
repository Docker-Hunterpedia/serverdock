<script lang="ts">
	// The steps of work that is running. Each says its state in a word, not only with a mark.
	import StatusIcon from './StatusIcon.svelte';
	let { steps, at, failed = false }: { steps: string[]; /** The index of the current step; -1 before the first. */ at: number; failed?: boolean } = $props();
</script>

<ol role="list" data-testid="steps">
	{#each steps as s, i (s)}
		{const now = $derived(i < at ? 'done' : i > at ? 'waiting' : failed ? 'failed' : 'now')}
		<li class={now}>
			<span class="mark" aria-hidden="true">{#if now === 'done'}<StatusIcon name="ok" />{:else if now === 'failed'}<StatusIcon name="error" />{:else}<i></i>{/if}</span>
			<span class="what">{s}</span>
			<span class="word">{now === 'done' ? 'Done' : now === 'failed' ? 'Failed' : now === 'now' ? 'Now' : 'Waiting'}</span>
		</li>
	{/each}
</ol>

<style>
	ol {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
	}
	li {
		display: grid;
		grid-template-columns: 1.25rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		padding: 0.5rem 0.875rem;
		border-bottom: 1px solid var(--line);
	}
	li:last-child {
		border-bottom: 0;
	}
	.mark {
		display: grid;
		place-items: center;
	}
	i {
		width: 0.875rem;
		height: 0.875rem;
		border: 1.5px solid var(--field);
		border-radius: 50%;
	}
	.now i {
		border-color: var(--accent-mark);
		border-top-color: transparent;
		animation: turn 0.9s linear infinite;
	}
	@keyframes turn {
		to {
			transform: rotate(1turn);
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.now i {
			animation: none;
		}
	}
	.waiting .what {
		color: var(--muted);
	}
	.now .what,
	.failed .what {
		font-weight: 600;
	}
	.word {
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
