<script lang="ts">
	import { page } from '$app/state';
	const from = $derived(page.url.searchParams.get('from'));
	import NewService from '../../../../lib/NewService.svelte';
</script>

<svelte:head>
	<title>{from === 'static' ? 'Publish a static site' : from === 'git' ? 'Deploy from a git repository' : 'Deploy a Docker image'} · ServerDock</title>
</svelte:head>

<NewService />
