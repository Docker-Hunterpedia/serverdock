<script lang="ts">
	// "Used by" of an image, volume or network: unknown when the container list was cut, never "not used".
	let { u }: { u: { known: boolean; names: string[]; more?: number } } = $props();
</script>

{#if !u.known}Unknown<small>the container list was cut</small>{:else if u.names.length === 0}Not used{:else}{u.names.join(', ')}{#if u.more}<small>and {u.more} more</small>{/if}{/if}
