<script lang="ts">
	// The Canvas tab of a project. A project that is new has no service yet, and is saved nowhere until it has one.
	import Canvas from '../../../../lib/Canvas.svelte';
	import NewKinds from '../../../../lib/NewKinds.svelte';
	import { createEntries } from '../../../../lib/projectcreate';
	import { isAdmin } from '../../../../lib/me.svelte';
	import { getProject } from '../../../../lib/project.svelte';

	const ctx = getProject();
</script>

<h2 class="sr">Canvas</h2>
{#if ctx.list.length === 0}
	{#if isAdmin()}
		<h2 class="first">What do you want to add first?</h2>
		<NewKinds project={ctx.project} />
		<p class="note">Or start from <a href="/templates">a template</a>. A template makes a project of its own.</p>
	{:else}
		<p class="note">There is nothing here yet. An administrator creates services.</p>
	{/if}
{:else if !ctx.positions}
	<p class="note">Loading the canvas…</p>
{:else}
	<Canvas {ctx} create={isAdmin() ? createEntries(ctx.project) : []} />
{/if}

<style>
	.first {
		margin: 0 0 1rem;
		font-size: 1.125rem;
	}
</style>
