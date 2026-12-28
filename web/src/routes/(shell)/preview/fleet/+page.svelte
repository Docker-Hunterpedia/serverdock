<script lang="ts">
	// PREVIEW (phase 3, part 3D): the five screens.
	import Card from '../../../../lib/Card.svelte';

	const SCREENS = [
		['M1', 'updates', 'Update several servers', 'Choose servers, set the order, watch it run.'],
		['M2', 'uptime', 'Uptime checks', 'Is each site up, how fast, and what happened.'],
		['M3', 'status', 'Status pages', 'Write the page your visitors see, and publish it when you want.'],
		['M4', 'staging', 'Copy a project to staging', 'With its data, and safe choices for real keys.'],
		['M5', 'databases', 'Database health', 'Connections, size and slow queries.']
	];
</script>

<Card id="screens" title="Screens" landmark={false}>
	<ul role="list">
		{#each SCREENS as [id, sub, title, text] (id)}
			<li><code>{id}</code><span><a href="/preview/fleet/{sub}">{title}</a><span class="small">{text}</span></span></li>
			{#if id === 'M3'}<li><code>M3</code><span><a href="/preview-status">The public status page</a><span class="small">What a visitor sees, outside the dashboard.</span></span></li>{/if}
		{/each}
	</ul>
</Card>

<style>
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		grid-template-columns: 2rem minmax(0, 1fr);
		align-items: baseline;
		gap: 0.875rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	li:first-child {
		padding-top: 0;
	}
	li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	code {
		color: var(--faint);
	}
	a {
		display: inline-flex;
		align-items: center;
		min-height: 1.75rem;
		font-weight: 600;
	}
</style>
