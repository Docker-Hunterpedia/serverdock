<script lang="ts">
	// The Networks tab of the project page (plan 0053). The frame (name, tabs) is the project's layout.
	import { page } from '$app/state';
	import ProjectNetworks from '../../../../../lib/networks/ProjectNetworks.svelte';

	const project = $derived(page.params.project ?? '');
</script>

{#key project}<ProjectNetworks {project} />{/key}
