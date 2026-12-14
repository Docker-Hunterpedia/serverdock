<script lang="ts">
	// "Used by" of an image, volume or network: unknown when the container list was cut, never "not used".
	let { u }: { u: { known: boolean; names: string[] | null; more?: number } } = $props();
	// A server that sends null for no names (v0.1.0 and v0.1.1-rc.1 did) means "not used", never a crash.
	const names = $derived(u.names ?? []);
</script>

{#if !u.known}Unknown<small>the container list was cut</small>{:else if names.length === 0}Not used{:else}{names.join(', ')}{#if u.more}<small>and {u.more} more</small>{/if}{/if}
