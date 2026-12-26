<script lang="ts">
	// An environment as a person reads it: its name, "Default" on production, and a line under it.
	import Badge from './Badge.svelte';
	import { PRODUCTION, environmentLine } from './environments';
	let { name }: { name: string } = $props();
</script>

<span class="en"><strong>{name}</strong>{#if name === PRODUCTION}{' '}<Badge symbol="★" word="Default" />{/if}</span>
<span class="line">{environmentLine(name)}</span>

<style>
	.en,
	.line {
		display: block;
		overflow-wrap: anywhere;
	}
	.line {
		color: var(--muted);
		font-size: 0.875rem;
	}
</style>
