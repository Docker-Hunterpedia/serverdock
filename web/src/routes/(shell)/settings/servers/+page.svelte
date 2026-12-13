<script lang="ts">
	// Servers moved out of Settings to /servers (plan 0031 D12). The old address redirects in the browser, replacing this
	// history entry; the root layout then moves focus to the new page's heading.
	import { goto } from '$app/navigation';
	import { onMount } from 'svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';

	onMount(() => void goto('/servers', { replaceState: true }));
</script>

<svelte:head>
	<title>Servers · ServerDock</title>
</svelte:head>

<PageHeading>Servers moved</PageHeading>
<p>Servers are now under Infrastructure. <a href="/servers">Open Servers</a></p>
