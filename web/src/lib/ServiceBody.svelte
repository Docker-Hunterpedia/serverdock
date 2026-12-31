<script lang="ts">
	// One service's page inside a dialog over its project (plan 0051 D14): the same page component, with a service of its own.
	import { onDestroy, onMount, untrack, type Component } from 'svelte';
	import Alerts from './Alerts.svelte';
	import { ServiceCtx, provideService } from './servicectx.svelte';

	type Guarded = { unsaved?: () => boolean; mayClose?: () => Promise<boolean> | boolean };
	let { project, name, Page }: { project: string; name: string; Page: Component } = $props();
	const ctx = new ServiceCtx();
	provideService(ctx);
	let alerts: Alerts | undefined = $state();
	// eslint-disable-next-line @typescript-eslint/no-explicit-any -- the page's own instance, read by what it exports
	let inner: any = $state.raw();
	ctx.focusAlert = () => alerts?.focus();
	untrack(() => {
		ctx.project = project;
		ctx.name = name;
	});
	onMount(() => void ctx.load(false));
	onDestroy(() => ctx.abort());

	export const unsaved = () => (inner as Guarded | undefined)?.unsaved?.() ?? false;
	export const mayClose = async () => (await (inner as Guarded | undefined)?.mayClose?.()) ?? true;
</script>

<Alerts error={ctx.error} links={ctx.links} status={ctx.status} bind:this={alerts} />
{#if ctx.service}
	<Page bind:this={inner} />
{:else if ctx.notFound}
	<p>There is no service called <code>{project}/{name}</code>. It may have been deleted.</p>
{:else if !ctx.loadError}
	<p class="note">Loading the service…</p>
{/if}
