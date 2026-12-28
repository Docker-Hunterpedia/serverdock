<script lang="ts">
	// The way of a visitor while both run: the old proxy stays in front and sends moved domains on to ServerDock.
	import PIcon from '../project/PIcon.svelte';
	import { product } from './move.svelte';
	let { moved, total }: { moved: number; total: number } = $props();
</script>

<figure>
	<div class="way" aria-hidden="true">
		<span class="box"><PIcon name="globe" /> Visitor</span>
		<span class="arrow"><PIcon name="open" /></span>
		<span class="box"><PIcon name="network" /> {product()}’s proxy<small>ports 80 and 443</small></span>
		<span class="arrow"><PIcon name="open" /></span>
		<span class="ends">
			<span class="box">Old app<small>{total - moved} of {total} apps</small></span>
			<span class="box new">ServerDock<small>{moved} of {total} apps</small></span>
		</span>
	</div>
	<figcaption>A visitor reaches {product()}’s proxy, which sends each domain to the old app or to ServerDock. {moved} of {total} apps are on ServerDock. monitor/agent stays outside and is served by {product()} until Finish.</figcaption>
</figure>

<style>
	figure {
		margin: 0;
	}
	.way {
		display: flex;
		align-items: center;
		justify-content: center;
		flex-wrap: wrap;
		gap: 0.75rem;
	}
	.box {
		display: grid;
		grid-template-columns: auto auto;
		justify-content: center;
		align-items: center;
		gap: 0 0.5rem;
		min-width: 9.5rem;
		padding: 0.625rem 0.875rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
		font-weight: 600;
		text-align: center;
	}
	small {
		grid-column: 1 / -1;
		color: var(--faint);
		font-weight: 400;
		font-size: 0.8125rem;
	}
	.ends {
		display: grid;
		gap: 0.5rem;
	}
	.new {
		border-color: var(--text);
	}
	.arrow {
		color: var(--muted);
		display: grid;
	}
	figcaption {
		margin-top: 0.75rem;
		color: var(--faint);
		font-size: 0.8125rem;
		text-align: center;
	}
	@media (max-width: 56.24rem) {
		.way {
			flex-direction: column;
		}
		.arrow {
			transform: rotate(90deg);
		}
		.box {
			width: 12rem;
		}
	}
</style>
