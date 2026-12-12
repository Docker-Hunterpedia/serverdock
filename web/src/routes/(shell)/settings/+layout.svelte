<script lang="ts">
	// Settings (plan 0027): the home at /settings, and one page per section under it. There is no second list of sections:
	// each section page has its own breadcrumb back to the home (SettingsSection). The main sidebar keeps one Settings item.
	import type { Snippet } from 'svelte';
	let { children }: { children: Snippet } = $props();
</script>

<div class="setmain">{@render children()}</div>
