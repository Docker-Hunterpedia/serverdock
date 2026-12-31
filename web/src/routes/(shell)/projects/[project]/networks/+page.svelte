<script lang="ts">
	// The Networks tab of the project page (plan 0053). The frame (name, tabs) is the project's layout.
	import { page } from '$app/state';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import ProjectNetworks from '../../../../../lib/networks/ProjectNetworks.svelte';
	import { docUrl } from '../../../../../lib/site';

	const project = $derived(page.params.project ?? '');
</script>

<div class="intro">
	<p>Which services of {project} can reach each other.</p>
	<GuideLink href={docUrl('guides/networks/')} about="networks" />
</div>

{#key project}<ProjectNetworks {project} />{/key}

<style>
	.intro {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		margin-bottom: 1rem;
	}
	.intro p {
		margin: 0;
		color: var(--muted);
	}
</style>
