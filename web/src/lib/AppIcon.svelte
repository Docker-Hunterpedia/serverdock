<script lang="ts">
	// The logo of a template's app, or its first two letters where there is none.
	let { id, name, logo }: { id: string; name: string; logo?: boolean } = $props();
	let failed = $state(false);
</script>

<span class={['ico', { logo: logo && !failed }]} aria-hidden="true">
	{#if logo && !failed}<img src="/api/v1/templates/{encodeURIComponent(id)}/logo" alt="" width="40" height="40" loading="lazy" decoding="async" onerror={() => (failed = true)} />{:else}{name.slice(0, 2)}{/if}
</span>

<style>
	.ico {
		display: grid;
		place-items: center;
		flex: none;
		width: 2.75rem;
		height: 2.75rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 600;
		text-transform: uppercase;
		overflow: hidden;
	}
	.logo {
		background: var(--logo);
	}
	img {
		width: 2.125rem;
		height: 2.125rem;
		object-fit: contain;
	}
</style>
