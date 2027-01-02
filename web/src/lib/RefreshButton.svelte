<script lang="ts">
	// Refresh in a page head: an icon with its name for screen readers. While a read is under way it stays focusable
	// and says so with aria-disabled.
	import Icon from './Icon.svelte';
	let { onclick, busy, label = 'Refresh' }: { onclick: () => void; busy?: boolean; label?: string } = $props();
</script>

<button type="button" class="icon-only" title={label} aria-disabled={busy ? 'true' : undefined} {onclick}><Icon name="refresh" /><span class="sr">{label}</span></button>
