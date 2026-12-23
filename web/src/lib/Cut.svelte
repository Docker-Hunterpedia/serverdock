<script lang="ts">
	// Text from a stranger (a path, a user agent): plain text, isolated in its direction, cut when
	// long with a way to see all of it.
	let { text, max = 80, what }: { text: string; max?: number; what: string } = $props();
	let all = $state(false);
</script>

<span class="cut"><bdi>{all || text.length <= max ? text : `${text.slice(0, max)}…`}</bdi>{#if text.length > max}
	<button type="button" class="link" aria-expanded={all} onclick={() => (all = !all)}>{all ? 'Show less' : 'Show all'}<span class="sr"> of the {what}</span></button>{/if}</span>

<style>
	.cut {
		overflow-wrap: anywhere;
	}
</style>
