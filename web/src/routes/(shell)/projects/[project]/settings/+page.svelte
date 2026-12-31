<script lang="ts">
	// The settings of one project (plan 0051 D13): its labels and its environments. The name in addresses cannot change.
	import { goto, beforeNavigate } from '$app/navigation';
	import { onDestroy, tick, untrack } from 'svelte';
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
	import { getService, listProjects, listServices, loadErrorMessage, mutationMessage, type Service } from '../../../../../lib/services';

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
	let busy = $state(false);
	/** Leaving the page ends the waiting; what was queued still runs. */
	let leaving: AbortController | undefined;
	onDestroy(() => leaving?.abort());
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
		(document.getElementById('settings-error') ?? document.getElementById('settings-said'))?.focus();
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
	// ---- delete the project (plan 0051 D13) ----------------------------------
	const others = $derived(envs.filter((e) => e.project !== ctx.project));
	let left = $state('');
	/** Said beside the button while the delete runs. */
	let progress = $state('');
	/** Waits until the delete job of one service has run. 'waiting': it did not say either way in 5 minutes. */
	async function gone(ref: string, stop: AbortSignal): Promise<'gone' | 'failed' | 'waiting'> {
		for (let i = 0; i < 150; i++) {
			await new Promise((r) => setTimeout(r, 2000));
			const s = (await listServices(stop)).find((x) => x.service === ref);
			if (!s) return 'gone';
			if (s.needs_attention?.startsWith('delete_')) return 'failed';
		}
		return 'waiting';
	}
	async function deleteProject() {
		if (busy) return;
		busy = true;
		[error, status, left] = ['', 'Reading what the delete touches…', ''];
		const name = ctx.project;
		// The apps go before the databases they use.
		const services = [...ctx.list].sort((a, b) => Number(!!a.database) - Number(!!b.database) || a.name.localeCompare(b.name));
		let found: Service[];
		let variables: string[];
		try {
			found = await Promise.all(services.map((s) => getService(s.service)));
			const sets = await runAction<components['schemas']['ProjectsVariablesOutput']>('projects.variables', { project: name });
			variables = sets.scopes.flatMap((s) => s.variables.map((v) => `\${{${s.scope}.${v.name}}}`));
		} catch (e) {
			busy = false;
			status = '';
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = `Nothing was deleted: ${msg}`;
			return;
		}
		status = '';
		const volumes = found.map((s) => [...new Set([...(s.volumes ?? []).filter((v) => v.kind === 'volume').map((v) => v.name ?? ''), ...(s.detached_volumes ?? []).map((d) => d.name)])]);
		const words = [
			...services.map((s, i) => `${s.name}${s.database ? ' (database)' : ''}${(found[i].domains ?? []).map((d) => `, ${d.name}`).join('')}${volumes[i].length ? `, volumes ${volumes[i].join(', ')}` : ''}`),
			...variables
		];
		const r = await form?.ask({
			title: `Delete the project ${name}?`,
			lines: ['Its services stop and go, with their deploy history and logs, apps before databases. This cannot be undone.', 'Kept: volumes unless ticked below, server folders, and backups stored elsewhere.'],
			...(words.length ? { list: { heading: 'What goes:', items: words } } : {}),
			...(volumes.some((v) => v.length)
				? { check: { label: 'Also delete volumes', hint: 'Unchecked: the volumes stay on the server with their data.', warning: 'The data in these volumes is deleted and cannot be recovered.', confirmChecked: `Delete ${name} and its volumes`, titleChecked: `Delete ${name} and its data?` } }
				: {}),
			...(found.some((s) => (s.domains ?? []).length) ? { option: { label: 'Keep DNS records', hint: 'The records ServerDock made stay at Cloudflare.' } } : {}),
			label: `Type ${name} to confirm`,
			value: '',
			confirm: `Delete ${name}`,
			match: name,
			invalid: `Type ${name} exactly as shown, then choose the Delete button.`,
			danger: true
		});
		if (!r?.ok) {
			busy = false;
			return void (status = 'Cancelled. Nothing was deleted.');
		}
		const stop = (leaving = new AbortController());
		let done = 0;
		try {
			for (const [i, s] of services.entries()) {
				progress = `Deleting ${s.name}, ${i + 1} of ${services.length}. Stay on this page.`;
				await runAction('services.delete', { service: s.service, of_project: true, ...(r.checked ? { delete_volumes: true, volumes: volumes[i] } : {}), ...(r.option ? { keep_dns: true } : {}) }, stop.signal, s.service);
				const end = await gone(s.service, stop.signal);
				if (end === 'failed') throw new Error(`${s.name} was not deleted: open it to see why.`);
				if (end === 'waiting') throw new Error(`ServerDock has not confirmed that ${s.name} is deleted. It may still be running. Open it to check.`);
				done++;
			}
			// The row goes with its last service, unless something of it still matters.
			let notice = '';
			if ((await listProjects(stop.signal)).includes(name)) notice = (await runAction<{ notice?: string }>('projects.delete', { project: name }, stop.signal, name)).notice ?? '';
			if (notice) {
				status = `${name} is deleted. ${notice}`;
				return;
			}
			progress = '';
			await goto('/');
		} catch (e) {
			if (stop.signal.aborted) return;
			const msg = e instanceof ApiError ? ((await loadErrorMessage(e)) === undefined ? '' : mutationMessage(e)) : e instanceof Error ? e.message : 'The delete stopped.';
			status = '';
			error = msg;
			const rest = services.slice(done).map((s) => s.name);
			left = rest.length ? `Deleted ${done} of ${services.length}. Still there: ${rest.join(', ')}.` : 'The services are deleted; the project is still there.';
			await ctx.load();
		} finally {
			[busy, progress] = [false, ''];
		}
	}
	/** Leaving stops the services that are not asked for yet from being deleted, so it is asked about. */
	beforeNavigate((nav) => {
		if (!progress || nav.to?.url.pathname.startsWith('/signed-out')) return;
		const to = nav.to?.url;
		nav.cancel();
		if (nav.willUnload || !to) return;
		void confirm?.ask({ title: 'Leave while the project is being deleted?', lines: ['The services that are left are not deleted.'], confirm: 'Leave', danger: true }).then((ok) => {
			if (!ok) return;
			progress = '';
			leaving?.abort();
			void goto(to);
		});
	});

	const count = (n: number) => (n === 0 ? 'No services yet' : `${n} ${n === 1 ? 'service' : 'services'}`);
</script>

<div class="page-col">
	{#if error}<p class="note" role="alert" id="settings-error" tabindex="-1">{error}</p>{/if}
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

	{#if isAdmin()}
		<section class="danger" aria-labelledby="del-title">
			<h2 id="del-title">Delete project</h2>
			{#if left}<p role="status">{left}</p>{/if}
			{const closed = $derived(base !== ctx.project ? `This is an environment of ${base}: delete it in the list above.` : others.length ? 'Delete its other environments first.' : '')}
			<p class="note" id="del-why">{closed || 'This removes the project, its services and its shared variables. It cannot be undone.'}</p>
			<button type="button" class="danger-confirm" aria-disabled={closed || busy ? 'true' : undefined} aria-describedby="del-why" onclick={() => !closed && deleteProject()}>Delete project</button>
			<p role="status">{progress}</p>
		</section>
	{/if}
</div>

<FormDialog bind:this={form} />
<ConfirmDialog bind:this={confirm} />

<style>
	.page-col {
		display: grid;
		gap: 1rem;
		max-width: 48rem;
	}
	.danger {
		padding: 1rem 1.25rem;
		border: 1px solid var(--red);
		border-radius: 0.75rem;
	}
	.danger h2 {
		font-size: 0.9375rem;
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
