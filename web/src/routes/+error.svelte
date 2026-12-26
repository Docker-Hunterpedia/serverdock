<script lang="ts">
	import { page } from '$app/state';
	import Logo from '../lib/Logo.svelte';
	import PageHeading from '../lib/PageHeading.svelte';

	const notFound = $derived(page.status === 404);
	const heading = $derived(notFound ? 'Page not found' : 'Something went wrong');
</script>

<svelte:head>
	<title>{heading} · ServerDock</title>
</svelte:head>

<main class="card">
	<p class="brand-line"><Logo />ServerDock</p>
	<PageHeading>{heading}</PageHeading>
	{#if !notFound}
		<p>{page.error?.message}</p>
		{#if page.status >= 500}
			<p><button type="button" onclick={() => location.reload()}>Try again</button></p>
		{/if}
	{/if}
	<p><a class="button" href="/">Go to your projects</a></p>
</main>
