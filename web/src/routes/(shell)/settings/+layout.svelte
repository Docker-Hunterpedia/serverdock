<script lang="ts">
	// Settings pages move between each other from the Settings home and from the path above each (SettingsSection).
	import type { Snippet } from 'svelte';
	let { children }: { children: Snippet } = $props();
</script>

<div class="setmain">{@render children()}</div>
