<script lang="ts">
	// Settings: the section list beside (on phones, above) the page. The page is one of Security, Registries, Builds, HTTPS, Panel address, Notifications, Housekeeping, Database backups, Panel backups and updates.
	import type { Snippet } from 'svelte';
	import SettingsNav from '../../../lib/SettingsNav.svelte';
	let { children }: { children: Snippet } = $props();
</script>

<div class="setgrid">
	<SettingsNav />
	<div class="setmain">{@render children()}</div>
</div>
