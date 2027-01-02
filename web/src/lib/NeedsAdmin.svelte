<script lang="ts">
	// A page opened by its address by somebody who may not use it (plan 0039, E).
	import PageHeading from './PageHeading.svelte';
</script>

<svelte:head>
	<title>This page needs an administrator · ServerDock</title>
</svelte:head>
<PageHeading>This page needs an administrator</PageHeading>
<p>You are signed in as a member: you can run the apps that exist. Ask an administrator for the rest.</p>
<p><a class="button" href="/projects">Back to your projects</a></p>
