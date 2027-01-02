<script lang="ts">
	// The environments of one project behind a button (plan 0039): choosing one goes to the same app there, or to that
	// project on Services when it has no app of that name. Read each time the list is opened; no polling.
	import { onDestroy, tick, untrack } from 'svelte';
	import EnvironmentName from './EnvironmentName.svelte';
	import Icon from './Icon.svelte';
	import { runAction } from './api';
	import type { components } from './api-types';
	import { isPreview } from './environments';
	import { isAdmin } from './me.svelte';
	import { loadErrorMessage, servicePath } from './services';

	type Info = components['schemas']['EnvironmentsGetOutput'];
	type Props = { project: string; app?: string; current: string; database?: boolean; onpick?: (project: string) => void };
	let { project, app, current, database = false, onpick }: Props = $props();

	let open = $state(false);
	let info: Info | undefined = $state();
	let failed = $state('');
	let button: HTMLButtonElement | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let panel: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;

	// The list hangs under the button; where that would pass the right edge, it moves left.
	$effect(() => {
		void info;
		void failed;
		if (!panel) return;
		panel.style.left = '0';
		panel.style.left = `${Math.min(0, document.documentElement.clientWidth - 8 - panel.getBoundingClientRect().right)}px`;
	});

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
	// The current one goes nowhere: the list closes and the place is kept.
	function pick(e: MouseEvent, to: string) {
		close();
		// Opening in a new tab or window leaves this page and its focus alone.
		if (e.ctrlKey || e.metaKey || e.shiftKey) return;
		if (to !== project) return onpick?.(to);
		e.preventDefault();
		button?.focus();
	}
	// Tab out of the list closes it. A press elsewhere is seen on the window: Safari gives a clicked link no focus, and iOS
	// may send no click for a tap on plain background.
	function focusout(e: FocusEvent) {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) close();
	}
	const outside = (e: PointerEvent) => {
		if (open && !root?.contains(e.target as Node)) close();
	};

	function rowOf(env: NonNullable<Info['environments']>[number]) {
		const has = !!app && (env.services ?? []).some((s) => s.name === app);
		const empty = !(env.services ?? []).length;
		const href = !has
			? onpick && !empty
				? `/services#env-${env.project}`
				: `/projects/${encodeURIComponent(env.project)}`
			: database
				? `/databases/${encodeURIComponent(env.project)}/${encodeURIComponent(app!)}`
				: servicePath({ project: env.project, name: app! });
		return { has, empty, href };
	}
</script>

<svelte:window onpointerdown={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the button and links inside) -->
<div class="envswitch" bind:this={root} onkeydown={keydown} onfocusout={focusout}>
	<button type="button" bind:this={button} aria-expanded={open} onclick={toggle}><span class="face"><span class="label">Environment</span> {current}<span class="sr">, of {app ?? project}</span> <Icon name="chevron" /></span></button>
	{#if open}
		<div class="panel" bind:this={panel} data-testid="env-switcher">
			{#if failed}
				<p role="alert">The environments could not be loaded: {failed}</p>
			{:else if !info}
				<p role="status">Loading the environments…</p>
			{:else}
				<ul role="list">
					{#each (info.environments ?? []).filter((e) => !isPreview(e.environment)) as env (env.project)}
						{const r = $derived(rowOf(env))}
						<li>
							<!-- A database page is not loaded again for another address of its own route. -->
							<a href={r.href} data-sveltekit-reload={database && r.has ? '' : undefined} aria-current={env.project === project ? 'true' : undefined} onclick={(e) => pick(e, env.project)}>
								<EnvironmentName name={env.environment} current={env.project === project} />
								{#if r.empty}<span class="why">No services yet</span>{:else if env.project !== project && app && !r.has}<span class="why">No app {app} here: opens its services</span>{/if}
							</a>
						</li>
					{/each}
				</ul>
				<a class="add" href="/services/environments?project={encodeURIComponent(info.project)}" onclick={close}>Compare and promote</a>
				{#if isAdmin() && !info.production_missing}
					<a class="add" href="/projects/{encodeURIComponent(info.project)}/settings#new-environment" onclick={close}><Icon name="plus" /> New environment</a>
				{/if}
			{/if}
		</div>
	{/if}
</div>

<style>
	.envswitch {
		position: relative;
		min-width: 0;
		max-width: 100%;
	}
	/* The button keeps the panel's target height; what is drawn inside it is smaller than the page's actions. */
	.envswitch > button {
		max-width: 100%;
		padding: 0;
		border: 0;
		background: none;
		overflow-wrap: anywhere;
	}
	.face {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.375rem;
		padding: 0.1875rem 0.625rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		font-size: 0.875rem;
	}
	@media (max-width: 56.24rem) {
		.face {
			font-size: 0.8125rem;
		}
	}
	button:hover .face {
		background: var(--surface-2);
	}
	.label {
		color: var(--muted);
		font-weight: 400;
	}
	.panel {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 5;
		width: max-content;
		min-width: min(15rem, calc(100vw - 2rem));
		max-width: min(22rem, calc(100vw - 2rem));
		max-height: min(24rem, 60vh);
		overflow-y: auto;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		background: var(--surface);
		text-align: left;
		font-size: 1rem;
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
	li + li,
	.add {
		border-top: 1px solid var(--line);
	}
	a {
		display: block;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		color: var(--text);
		text-decoration: none;
		overflow-wrap: anywhere;
	}
	/* Inside the scrolling list the ring is drawn inward, so it is never cut off. */
	a:focus-visible {
		outline-offset: -3px;
	}
	a[aria-current] {
		box-shadow: inset 3px 0 0 var(--text);
		background: var(--surface-soft);
	}
	a:hover {
		text-decoration: underline;
	}
	.add {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		font-weight: 600;
	}
	.why {
		display: block;
		font-size: 0.875rem;
		font-weight: 600;
	}
</style>
