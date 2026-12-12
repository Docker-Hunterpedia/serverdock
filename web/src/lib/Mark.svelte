<script lang="ts">
	// Draws a data-layer mark: the status icon when there is one, otherwise the glyph. Always hidden from assistive technology;
	// the word beside it carries the meaning.
	import StatusIcon from './StatusIcon.svelte';
	import type { IconName } from './mark';
	let { symbol, icon }: { symbol?: string; icon?: IconName } = $props();
</script>

{#if icon}<StatusIcon name={icon} />{:else if symbol}<span aria-hidden="true">{symbol}</span>{/if}
