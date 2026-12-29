<script lang="ts">
	// The networks of a project as a page of its own (plan 0053). The content is a component, so that the project page's
	// Networks tab can show the same.
	import { page } from '$app/state';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import ProjectNetworks from '../../../../../lib/networks/ProjectNetworks.svelte';
	import { docUrl } from '../../../../../lib/site';

	const project = $derived(page.params.project ?? '');
</script>

<svelte:head>
	<title>Networks · {project} · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/">Projects</a>{' '}/ <a href="/projects/{encodeURIComponent(project)}">{project}</a></p>
		<PageHeading>Networks</PageHeading>
		<p class="sub">Which services of {project} can reach each other.</p>
	</div>
	<div class="actions"><GuideLink href={docUrl('guides/networks/')} about="networks" /></div>
</div>

{#key project}<ProjectNetworks {project} />{/key}
