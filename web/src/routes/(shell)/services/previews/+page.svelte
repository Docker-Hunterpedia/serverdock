<script lang="ts">
	import Empty from '../../../../lib/Empty.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
</script>

<svelte:head>
	<title>Previews · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb">
	<ol class="crumbs onbar" role="list">
		<li><a href="/projects">Projects</a></li>
		<li><span aria-current="page">Previews</span></li>
	</ol>
</nav>
<div class="head"><PageHeading>Previews</PageHeading></div>
<Empty icon="overview">
	<p>Open a project and use its Previews tab.</p>
	<p><a class="button" href="/projects">Your projects</a></p>
</Empty>
