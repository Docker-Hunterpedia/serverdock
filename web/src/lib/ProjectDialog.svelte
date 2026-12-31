<script lang="ts" module>
	export type Shown = { kind: 'application' | 'database' | 'compose' } | { kind: 'logs' | 'environment' | 'terminal'; name: string };
</script>

<script lang="ts">
	// What opens over a project's page (plan 0051 D14): the create forms, and a service's logs, variables and terminal.
	// Each is the page's own component, loaded when it is opened, and each has a link to the full page.
	import type { Component } from 'svelte';
	import { afterNavigate, beforeNavigate, goto } from '$app/navigation';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';

	let { project, onclose, onmade }: { project: string; onclose?: () => void; onmade?: (name: string, said: string) => void } = $props();
	// eslint-disable-next-line @typescript-eslint/no-explicit-any -- each body has its own props
	type Body = Component<any>;
	const BODIES: Record<Shown['kind'], () => Promise<{ default: Body }>> = {
		application: () => import('./NewService.svelte'),
		database: () => import('./NewDatabase.svelte'),
		compose: () => import('./ComposeForm.svelte'),
		logs: () => import('../routes/(shell)/services/[project]/[name]/(service)/logs/+page.svelte'),
		environment: () => import('../routes/(shell)/services/[project]/[name]/(service)/environment/+page.svelte'),
		terminal: () => import('../routes/(shell)/services/[project]/[name]/(service)/terminal/+page.svelte')
	};
	const TITLES = { application: 'New application', database: 'New database', compose: 'Compose stack', logs: 'Logs of', environment: 'Variables of', terminal: 'Terminal in' };
	const KINDS = [
		['image', 'Docker image'],
		['git', 'Git repository'],
		['static', 'Static site']
	];

	let shown: Shown | undefined = $state.raw();
	let Loaded: Body | undefined = $state.raw();
	let ServicePage: Body | undefined = $state.raw();
	let failed = $state(false);
	let from = $state('image');
	let typed = false;
	let dialog: Dialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	// eslint-disable-next-line @typescript-eslint/no-explicit-any -- ServiceBody's instance, read by what it exports
	let body: any = $state.raw();

	export async function open(what: Shown) {
		[shown, Loaded, failed, typed, from] = [what, undefined, false, false, 'image'];
		dialog?.open();
		try {
			const page = (await BODIES[what.kind]()).default;
			if (shown !== what) return;
			if ('name' in what) {
				ServicePage = page;
				Loaded = (await import('./ServiceBody.svelte')).default as Body;
			} else Loaded = page;
		} catch {
			failed = true;
		}
	}

	const name = $derived(shown && 'name' in shown ? shown.name : '');
	const full = $derived.by(() => {
		const q = `?project=${encodeURIComponent(project)}`;
		if (shown && 'name' in shown) return `/services/${encodeURIComponent(project)}/${encodeURIComponent(shown.name)}/${shown.kind}`;
		if (shown?.kind === 'application') return `/services/new${q}${from === 'image' ? '' : `&from=${from}`}`;
		return shown?.kind === 'database' ? `/databases/new${q}` : `/compose${q}`;
	});

	const losing = (): boolean => !!(shown && 'name' in shown ? body?.unsaved?.() : typed);
	/** Escape, Close and Back: a shell that runs and text that is not saved are asked about first. */
	async function close(): Promise<boolean> {
		if (body?.mayClose && !(await body.mayClose())) return false;
		if (losing() && !(await confirm?.ask({ title: 'Close and lose what you typed?', lines: ['It is not saved.'], confirm: 'Close', danger: true }))) return false;
		dialog?.close();
		done();
		return true;
	}
	/** A create form that has made its service: the dialog goes, and the page shows the new card. */
	export function created() {
		typed = false;
		dialog?.close();
		done();
	}
	// Back closes the dialog, and the page under it stays. A link that leads away asks first when something would be
	// lost. A running terminal asks by itself (TerminalView), so it is not asked about twice.
	beforeNavigate((nav) => {
		// A lost session is never asked about.
		if (!shown || nav.to?.url.pathname === '/signed-out') return;
		const terminal = shown.kind === 'terminal';
		if (nav.type === 'popstate') {
			if (terminal) return;
			nav.cancel();
			void close();
		} else if (!terminal && losing()) {
			const to = nav.to?.url;
			nav.cancel();
			if (nav.willUnload || !to) return;
			void close().then((closed) => {
				if (closed) void goto(to);
			});
		}
	});
	function done() {
		if (!shown) return;
		shown = Loaded = undefined;
		onclose?.();
	}
	// A link inside the dialog leads away: the dialog must not stay over the next page.
	afterNavigate(() => {
		if (!shown) return;
		dialog?.close();
		done();
	});
</script>

<Dialog bind:this={dialog} large headingFirst dismissable={false} onrefuse={close} title={shown ? `${TITLES[shown.kind]}${name ? ` ${name}` : ''}` : ''}>
	<div class="bar">
		<a href={full}>Open full page</a>
		<button type="button" onclick={close}>Close</button>
	</div>
	<!-- Outside what counts as typed: choosing a kind loses nothing. -->
	{#if shown?.kind === 'application'}
		<fieldset>
			<legend>Runs from</legend>
			<div class="choices">
				{#each KINDS as [id, label] (id)}<label class="choice"><input type="radio" name="from" value={id} bind:group={from} /> {label}</label>{/each}
			</div>
		</fieldset>
	{/if}
	<!-- svelte-ignore a11y_no_static_element_interactions (only notes that something was typed) -->
	<div oninput={() => (typed = true)}>
		{#if failed}
			<p class="note">This could not be loaded. Use Open full page.</p>
		{:else if !Loaded}
			<p class="note">Loading…</p>
		{:else if shown && 'name' in shown}
			{#key shown}<Loaded bind:this={body} {project} name={shown.name} Page={ServicePage} />{/key}
		{:else if shown?.kind === 'application'}
			<Loaded dialog inProject={project} {from} done={onmade} />
		{:else}
			<Loaded dialog inProject={project} done={onmade} />
		{/if}
	</div>
</Dialog>
<ConfirmDialog bind:this={confirm} />

<style>
	.bar a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.bar {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 1rem;
		align-items: center;
		justify-content: space-between;
		margin-bottom: 1rem;
	}
</style>
