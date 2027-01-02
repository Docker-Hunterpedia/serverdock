<script lang="ts">
	// One thing that can be done from a card: its name, one sentence that says what pressing does, and the button at the
	// end (under the text on a phone). Rows that follow each other have a line between them.
	import type { Snippet } from 'svelte';
	let { name, children, action }: { name: string; /** The sentence under the name. */ children: Snippet; action: Snippet } = $props();
</script>

<div class="action-row">
	<div class="what">
		<b>{name}</b>
		<p>{@render children()}</p>
	</div>
	<div class="go">{@render action()}</div>
</div>

<style>
	.action-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.75rem 1.5rem;
		padding: 0.75rem 0;
	}
	.action-row:first-child {
		padding-top: 0;
	}
	.action-row:last-child {
		padding-bottom: 0;
	}
	/* A row after another row, or after what the card says first. */
	:global(*) + .action-row {
		border-top: 1px solid var(--line);
		padding-top: 0.75rem;
	}
	/* After facts or text the line keeps away from the last of them. */
	:global(:not(.action-row)) + .action-row {
		margin-top: 0.75rem;
	}
	.what {
		flex: 1 1 10rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	b {
		font-weight: 600;
	}
	p {
		margin: 0.125rem 0 0;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.go {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-left: auto;
	}
	@media (max-width: 56.24rem) {
		.what {
			flex-basis: 100%;
		}
		.go {
			margin-left: 0;
		}
	}
</style>
