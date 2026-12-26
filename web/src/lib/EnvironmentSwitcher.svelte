<script lang="ts">
	// The environments of one project behind a button (plan 0039): choosing one goes to the same app there, or to that
	// project on Services when it has no app of that name. Read each time the list is opened; no polling.
	import { onDestroy, tick, untrack } from 'svelte';
	import EnvironmentName from './EnvironmentName.svelte';
	import { runAction } from './api';
	import type { components } from './api-types';
	import { isAdmin } from './me.svelte';
	import { loadErrorMessage, servicePath } from './services';

	type Info = components['schemas']['EnvironmentsGetOutput'];
	type Props = { project: string; app?: string; current: string; database?: boolean };
	let { project, app, current, database = false }: Props = $props();

	let open = $state(false);
	let info: Info | undefined = $state();
	let failed = $state('');
	let button: HTMLButtonElement | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;

	function close() {
		ctrl?.abort();
		ctrl = undefined;
		open = false;
	}
	// Another page of the same kind reuses this component: what was open was about the one before.
	$effect(() => {
		void project;
		void app;
		untrack(close);
	});
	onDestroy(close);

	async function toggle() {
		if (open) return close();
		open = true;
		info = undefined;
		failed = '';
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<Info>('environments.get', { project }, c.signal);
			if (c === ctrl) info = out;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) failed = msg;
		}
	}

	async function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		close();
		await tick();
		button?.focus();
	}
	// Tab out of the list closes it. A click elsewhere is seen on the window: Safari gives a clicked link no focus.
	function focusout(e: FocusEvent) {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) close();
	}
	const outside = (e: MouseEvent) => {
		if (open && !root?.contains(e.target as Node)) close();
	};

	function rowOf(env: NonNullable<Info['environments']>[number]) {
		const has = !!app && (env.services ?? []).some((s) => s.name === app);
		const href = !has
			? `/services#env-${env.project}`
			: database
				? `/databases/${encodeURIComponent(env.project)}/${encodeURIComponent(app!)}`
				: servicePath({ project: env.project, name: app! });
		return { has, href };
	}
</script>

<svelte:window onclick={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the button and links inside) -->
<div class="envswitch" bind:this={root} onkeydown={keydown} onfocusout={focusout}>
	<button type="button" bind:this={button} aria-expanded={open} onclick={toggle}><span class="sr">Environment of {app ?? project}: </span>{current || 'Environment'} <span aria-hidden="true">▾</span></button>
	{#if open}
		<div class="panel" data-testid="env-switcher">
			{#if failed}
				<p role="alert">The environments could not be loaded: {failed}</p>
			{:else if !info}
				<p role="status">Loading the environments…</p>
			{:else}
				<ul role="list">
					{#each info.environments ?? [] as env (env.project)}
						{@const r = rowOf(env)}
						<li>
							<!-- A database page is not loaded again for another address of its own route. -->
							<a href={r.href} data-sveltekit-reload={database && r.has ? '' : undefined} aria-current={env.project === project ? 'true' : undefined} onclick={close}>
								<EnvironmentName name={env.environment} />
								{#if env.project === project}<span class="note">Current environment</span>
								{:else if app && !r.has}<span class="note">No app {app} here: opens its list of services</span>{/if}
							</a>
						</li>
					{/each}
				</ul>
				{#if isAdmin() && !info.production_missing}
					<a class="add" href="/services/clone?project={encodeURIComponent(info.project)}&as=environment" onclick={close}>New environment</a>
				{/if}
			{/if}
		</div>
	{/if}
</div>

<style>
	.envswitch {
		margin: 0.375rem 0;
		min-width: 0;
	}
	.envswitch > button {
		max-width: 100%;
		overflow-wrap: anywhere;
	}
	.panel {
		margin-top: 0.25rem;
		max-width: 22rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface);
		text-align: left;
		font-weight: 400;
	}
	p {
		margin: 0;
		padding: 0.5rem 0.75rem;
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	a {
		display: block;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		border-bottom: 1px solid var(--line);
		color: var(--text);
		text-decoration: none;
		overflow-wrap: anywhere;
	}
	a[aria-current] {
		box-shadow: inset 3px 0 0 var(--text);
		background: var(--surface-soft);
	}
	a:hover {
		text-decoration: underline;
	}
	.add {
		border-bottom: 0;
		text-decoration: underline;
	}
	.note {
		display: block;
		font-size: 0.875rem;
		font-weight: 600;
	}
</style>
