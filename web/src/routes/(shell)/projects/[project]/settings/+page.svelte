<script lang="ts">
	// The settings of one project (plan 0051 D13): its labels and its environments. The name in addresses cannot change.
	import { tick, untrack } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import FormDialog from '../../../../../lib/FormDialog.svelte';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import MenuButton, { type MenuEntry } from '../../../../../lib/MenuButton.svelte';
	import type { components } from '../../../../../lib/api-types';
	import { ApiError, runAction } from '../../../../../lib/api';
	import { PRODUCTION, environmentNameError, isPreview } from '../../../../../lib/environments';
	import { isAdmin } from '../../../../../lib/me.svelte';
	import { getProject } from '../../../../../lib/project.svelte';
	import { docUrl } from '../../../../../lib/site';
	import { loadErrorMessage, mutationMessage } from '../../../../../lib/services';

	type Info = components['schemas']['EnvironmentsGetOutput'];
	type Env = NonNullable<Info['environments']>[number];
	const ctx = getProject();
	const base = $derived(ctx.ref?.environment_of || ctx.project);

	let title = $state('');
	let description = $state('');
	// What was read fills the fields once, and again after a save.
	$effect(() => {
		const [t, d] = [ctx.title, ctx.description];
		untrack(() => ([title, description] = [t, d]));
	});

	let info: Info | undefined = $state.raw();
	let status = $state('');
	let error = $state('');
	let busy = false;
	let form: FormDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();

	async function readEnvironments() {
		try {
			info = await runAction<Info>('environments.get', { project: ctx.project });
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = `The environments could not be loaded: ${msg}`;
		}
	}
	$effect(() => {
		void ctx.project;
		untrack(readEnvironments);
	});
	const envs = $derived((info?.environments ?? []).filter((e) => !isPreview(e.environment)));

	/** Sends one change, reads again and says what happened. */
	async function change(said: string, send: () => Promise<unknown>) {
		if (busy) return;
		busy = true;
		[error, status] = ['', 'Request sent, waiting for the answer…'];
		try {
			const out = (await send()) as { notice?: string } | undefined;
			await Promise.all([ctx.load(), readEnvironments()]);
			status = [said, out?.notice].filter(Boolean).join(' ');
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			status = '';
			if ((await loadErrorMessage(e)) !== undefined) error = `Nothing was changed: ${mutationMessage(e)}`;
		} finally {
			busy = false;
		}
		await tick();
		document.getElementById('settings-said')?.focus();
	}

	function save(e: SubmitEvent) {
		e.preventDefault();
		void change('Saved.', () => runAction('projects.about_set', { project: base, title: title.trim(), description: description.trim() }));
	}

	async function askName(heading: string, lines: string[], value: string, button: string) {
		const r = await form?.ask({ title: heading, lines, label: 'Environment name', value, hint: 'For example staging or test.', confirm: button }, async (name) => environmentNameError(name) || undefined);
		return r?.ok ? r.value : '';
	}
	async function add() {
		const name = await askName('New empty environment', ['It starts with no services. Add them with Create on its page.'], '', 'Create environment');
		if (name) await change(`Environment ${name} created. It has no services yet.`, () => runAction('environments.create', { project: base, name, empty: true }));
	}
	async function rename(env: Env) {
		const name = await askName(`Rename ${env.environment}`, [`The project ${env.project} keeps its name. Its apps get the new SD_ENV at their next deploy.`], env.environment, 'Rename');
		if (name && name !== env.environment) await change(`Renamed to ${name}.`, () => runAction('environments.set', { project: env.project, of: base, name }));
	}
	async function remove(env: Env) {
		const name = env.project;
		if (!(await confirm?.ask({ title: `Delete the ${env.environment} environment?`, lines: [`It has no services. The project ${name} goes, with the variables of this environment.`], confirm: `Delete ${name}` }))) return;
		await change(`${name} is deleted.`, () => runAction('environments.delete', { project: name, services: [] }, undefined, name));
	}
	function menu(env: Env): MenuEntry[] {
		const open: MenuEntry = { label: 'Open', icon: 'list', href: `/projects/${encodeURIComponent(env.project)}` };
		if (!isAdmin() || env.environment === PRODUCTION) return [open];
		const full = (env.services ?? []).length > 0;
		return [
			open,
			{ label: 'Rename', onpick: () => void rename(env) },
			'separator',
			full
				? { label: 'Delete with its services', hint: 'On the Environments page', danger: true, href: `/services/environments?project=${encodeURIComponent(base)}` }
				: { label: 'Delete', danger: true, onpick: () => void remove(env) }
		];
	}
	const count = (n: number) => (n === 0 ? 'No services yet' : `${n} ${n === 1 ? 'service' : 'services'}`);
</script>

<div class="page-col">
	{#if error}<p class="note" role="alert">{error}</p>{/if}
	<p class="note" id="settings-said" role="status" tabindex="-1">{status}</p>

	<Card id="general" title="General">
		<p class="note">Address name: <code>{base}</code> (used in addresses and by other services; cannot be changed)</p>
		{#if isAdmin()}
			<form onsubmit={save}>
				<Field id="p-title" label="Title (only a label)" bind:value={title} maxlength={60} />
				<Field id="p-desc" label="Description" bind:value={description} maxlength={500} />
				<button type="submit" class="primary">Save changes</button>
			</form>
		{:else}
			<p>{ctx.title || 'No title'}</p>
			<p>{ctx.description || 'No description'}</p>
		{/if}
	</Card>

	<Card id="environments" title="Environments">
		{#snippet actions()}
			<GuideLink href={docUrl('guides/project-settings/')} about="project settings and environments" />
			{#if isAdmin() && info && !info.production_missing}<button type="button" onclick={add}>New environment</button>{/if}
		{/snippet}
		{#if !info}
			<p class="note">Loading the environments…</p>
		{:else}
			<ul class="envs" role="list">
				{#each envs as env (env.project)}
					<li>
						<span class="n"><b>{env.environment}</b> <span class="p">{env.project}</span></span>
						<span class="c">{count((env.services ?? []).length)}</span>
						<MenuButton label="Actions for {env.environment}" compact items={menu(env)} />
					</li>
				{/each}
			</ul>
			{#if isAdmin() && !info.production_missing}<p class="note"><a href="/services/clone?project={encodeURIComponent(base)}&as=environment">Copy production into a new environment</a></p>{/if}
		{/if}
	</Card>
</div>

<FormDialog bind:this={form} />
<ConfirmDialog bind:this={confirm} />

<style>
	.page-col {
		display: grid;
		gap: 1rem;
		max-width: 48rem;
	}
	.envs {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.envs li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.n {
		flex: 1 1 10rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.p,
	.c {
		color: var(--faint);
	}
</style>
