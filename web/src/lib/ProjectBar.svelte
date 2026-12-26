<script lang="ts">
	// The path of the project that is open, under the top bar: project, environment, app, and the project's own pages. The
	// project's name opens the list of the others. The list is read when another project is opened; no polling.
	import { untrack } from 'svelte';
	import EnvironmentSwitcher from './EnvironmentSwitcher.svelte';
	import Icon from './Icon.svelte';
	import type { ProjectRef } from './environments';
	import { projectPath } from './nav';
	import { previewNumber } from './previews';
	import { listProjectRefs, servicePath } from './services';

	let { project, app, database = false, path }: { project: string; app?: string; database?: boolean; path: string } = $props();
	let refs: ProjectRef[] | undefined = $state();
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();

	$effect(() => {
		void project;
		untrack(() => {
			open = false;
			listProjectRefs().then(
				(r) => (refs = r),
				() => {} // the page says what went wrong; the path still shows the name from the address
			);
		});
	});
	const ref = $derived(refs?.find((r) => r.name === project));
	const base = $derived(ref?.environment_of || project);
	const others = $derived((refs ?? []).filter((r) => !r.environment_of));
	const q = $derived(`?project=${encodeURIComponent(base)}`);
	const tabs = $derived([
		{ href: projectPath(project), label: 'Services', on: !path.startsWith('/services/environments') && !path.startsWith('/services/previews') },
		{ href: `/services/environments${q}`, label: 'Environments', on: path.startsWith('/services/environments') },
		{ href: `/services/previews${q}`, label: 'Previews', on: path.startsWith('/services/previews') }
	]);

	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		open = false;
		button?.focus();
	}
	const outside = (e: PointerEvent) => {
		if (open && !root?.contains(e.target as Node)) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

<div class="pathrow">
	<nav aria-label="Where you are"><ol class="path" role="list">
		<li>
			<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the button and links inside) -->
			<div class="pick" bind:this={root} onkeydown={keydown} onfocusout={left}>
				<button type="button" bind:this={button} aria-expanded={open} onclick={() => (open = !open)}><span class="sr">Project </span><b>{base}</b> <Icon name="chevron" /></button>
				{#if open}
					<div class="pop">
						<ul role="list">
							{#each others as o (o.name)}
								<li><a href={projectPath(o.name)} aria-current={o.name === base ? 'true' : undefined} onclick={() => (open = false)}>{o.name}{#if o.name === base}<span aria-hidden="true">✓</span>{/if}</a></li>
							{/each}
						</ul>
						<a class="all" href="/">All projects</a>
					</div>
				{/if}
			</div>
		</li>
		{#if ref?.environment && !previewNumber(ref.environment)}
			<li><EnvironmentSwitcher {project} {app} {database} current={ref.environment} /></li>
		{:else if ref?.environment}
			<li><span>{ref.environment}</span></li>
		{/if}
		{#if app}<li><a href={database ? `/databases/${encodeURIComponent(project)}/${encodeURIComponent(app)}` : servicePath({ project, name: app })}>{app}</a></li>{/if}
	</ol></nav>
	<nav aria-label="Project pages" class="ptabs">
		{#each tabs as t (t.href)}<a href={t.href} aria-current={t.on ? (path === t.href ? 'page' : 'true') : undefined}>{t.label}</a>{/each}
	</nav>
</div>

<style>
	.pathrow {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 1.5rem;
		width: 100%;
	}
	.path {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		min-width: 0;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.path > li {
		display: flex;
		align-items: center;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.path > li + li::before {
		content: '/';
		content: '/' / '';
		padding: 0 0.5rem;
		color: var(--faint);
	}
	.path a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-weight: 600;
		text-decoration: none;
	}
	/* In the path the environment is only its name; the word stays for screen readers. */
	.path :global(.envswitch .label) {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
	}
	.path :global(.envswitch .face) {
		border: 0;
		padding: 0.1875rem 0.375rem;
		margin-left: -0.375rem;
		background: none;
	}
	.path :global(.envswitch button:hover .face) {
		background: var(--surface-2);
	}
	.pick {
		position: relative;
	}
	.pick > button {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		padding: 0 0.375rem;
		margin-left: -0.375rem;
		border: 0;
		background: none;
		overflow-wrap: anywhere;
	}
	.pick > button:hover {
		background: var(--surface-2);
	}
	.pick :global(.icon),
	.path :global(.envswitch .icon) {
		width: 0.875rem;
		height: 0.875rem;
		color: var(--faint);
	}
	.pop {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 8;
		min-width: 15rem;
		max-height: min(24rem, 60vh);
		overflow-y: auto;
		padding: 0.25rem;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		background: var(--surface);
	}
	.pop ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.pop a {
		display: flex;
		justify-content: space-between;
		padding: 0 0.625rem;
		border-radius: 0.375rem;
		font-weight: 500;
	}
	.pop a:hover,
	.pop a[aria-current] {
		background: var(--surface-2);
	}
	.pop .all {
		margin-top: 0.25rem;
		color: var(--muted);
	}
	.ptabs {
		display: flex;
		align-self: stretch;
		gap: 1.25rem;
		margin-left: auto;
	}
</style>
