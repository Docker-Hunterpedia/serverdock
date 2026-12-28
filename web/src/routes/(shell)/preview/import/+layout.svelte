<script lang="ts">
	// PREVIEW (phase 3, 3B): importing from Dokploy or Coolify. The address can name a step's state (see preset()).
	import { page } from '$app/state';
	import { untrack } from 'svelte';
	import { preset } from '../../../../lib/preview/import/move.svelte';

	let { children } = $props();
	$effect.pre(() => {
		// Only a new address applies a preset: what it writes must not run it again.
		void page.url.search;
		untrack(() => preset(page.url.searchParams));
	});
</script>

{@render children()}
