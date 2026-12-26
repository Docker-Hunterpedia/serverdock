<script lang="ts">
	// An environment as a person reads it: its name, "Default" on production, and a line under it.
	import Badge from './Badge.svelte';
	import { PRODUCTION, environmentLine } from './environments';
	let { name, current = false }: { name: string; current?: boolean } = $props();
</script>

<span class="en"><strong>{name}</strong>{#if name === PRODUCTION}{' '}<Badge symbol="★" word="Default" />{/if}</span>
<!-- Current is on the second line: beside the name and Default it wraps on a phone with a wide font. -->
<span class="line">{environmentLine(name)}{#if current}{' '}<span class="now"><span aria-hidden="true">✓</span> Current</span>{/if}</span>

<style>
	.en {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.375rem;
		min-height: 1.625rem;
		overflow-wrap: anywhere;
	}
	.now {
		margin-left: auto;
		padding-left: 0.75rem;
		color: var(--text);
		font-weight: 600;
	}
	.line {
		display: flex;
		flex-wrap: wrap;
		overflow-wrap: anywhere;
		color: var(--muted);
		font-size: 0.875rem;
	}
</style>
