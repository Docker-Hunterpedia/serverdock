<script lang="ts">
	// Servers moved out of Settings to /servers (plan 0031 D12). The old address redirects in the browser, replacing this
	// history entry; the route change then moves focus to the new page's heading (the root layout does that for a goto, but not
	// for a redirect from a load function). Nothing here is shown or read while it happens: the content is hidden.
	import { goto } from '$app/navigation';
	import { onMount } from 'svelte';

	onMount(() => void goto('/servers', { replaceState: true }));
</script>

<svelte:head>
	<title>Servers · ServerDock</title>
</svelte:head>

<div hidden>
	<p>Servers are now under Infrastructure. <a href="/servers">Open Servers</a></p>
</div>
