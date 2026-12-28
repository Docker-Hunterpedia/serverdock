<script lang="ts">
	// PREVIEW (phase 3): the canvas. A phone opens the project on the grid; the Canvas tab still comes here.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import Canvas from '../../../../lib/preview/project/Canvas.svelte';
	import { shop } from '../../../../lib/preview/project/state.svelte';
	import { screen } from '../../../../lib/screen.svelte';

	const toGrid = !screen.wide && page.url.searchParams.get('view') !== 'canvas';
	onMount(() => {
		if (toGrid) void goto('/preview/project/grid', { replaceState: true });
	});
</script>

<svelte:head><title>Canvas · {shop.name} · ServerDock</title></svelte:head>

<div class="sr"><PageHeading>Canvas of {shop.name}</PageHeading></div>
{#if !toGrid}<Canvas />{/if}
