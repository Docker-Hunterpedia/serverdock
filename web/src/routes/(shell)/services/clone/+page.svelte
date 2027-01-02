<script lang="ts">
	import Empty from '../../../../lib/Empty.svelte';
	// Clone a project (plan 0038, track F) or add an environment (plan 0039): the same services under a new name. Nothing is deployed, and the answer lists
	// what was left out or changed, so the person knows what to set before the first deploy.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import { PRODUCTION, QUICK_NAMES, environmentNameError, isPreview, projectNameError, type ProjectRef } from '../../../../lib/environments';
	import { mutationMessage, servicePath } from '../../../../lib/services';
	import { acceptNames } from '../../../../lib/sharedvars';

	type Cloned = components['schemas']['ProjectsCloneOutput'];
	type Created = Cloned & { environment?: string; environment_of?: string };
	// One form for both (plan 0039): ?as=environment makes an environment of the project instead of an independent copy.
	const from = $derived(page.url.searchParams.get('project') ?? '');
	const asEnv = $derived(page.url.searchParams.get('as') === 'environment');
	/** The project's existing environments, to choose which one is copied. */
	let sources: ProjectRef[] = $state([]);
	let sourcesError = $state('');
	let sourcesRead = $state(false);
	// Shown once it is known which exist.
	const quick = $derived(sourcesRead ? QUICK_NAMES.filter((n) => !sources.some((s) => s.environment === n)) : []);
	let source = $state(PRODUCTION);
	let envName = $state('');
	let envError = $state('');
	let to = $state(page.url.searchParams.get('to') ?? '');
	let secrets: 'names' | 'copy' = $state('names');
	let nameError = $state('');
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	/** Project variables that would take the new environment into production's database: named by a refusal, ticked to go on. */
	let shared: string[] = $state([]);
	let accept = $state(false);
	let done: Created | undefined = $state();
	let alerts: Alerts | undefined = $state();
	const derivedName = $derived(envName.trim() ? `${from}-${envName.trim()}` : '');
	// The server refuses a derived name over 30 characters and asks for one: the field appears then.
	const tooLong = $derived(derivedName.length > 30);
	const ctrl = new AbortController();
	onMount(async () => {
		if (!asEnv) return;
		try {
			const r = await runAction<{ projects: ProjectRef[] }>('projects.list', {}, ctrl.signal);
			sources = r.projects.filter((p) => p.environment_of === from && !isPreview(p.environment));
			sourcesRead = true;
		} catch (e) {
			// Production is what is copied then; a session that ended is said on submit.
			if (ctrl.signal.aborted) return;
			if (!(e instanceof ApiError)) throw e;
			sourcesError = e.message;
			sourcesRead = true;
		}
	});
	onDestroy(() => {
		ctrl.abort();
	});

	const notesOf = (service: string) => (done?.notes ?? []).filter((n) => n.service === service);
	const path = (service: string) => {
		const [project, name] = service.split('/');
		return servicePath({ project, name });
	};

	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const env = envName.trim();
		const name = asEnv && !tooLong ? derivedName : to.trim();
		envError = asEnv ? environmentNameError(env) : '';
		const needsName = !asEnv || (!envError && tooLong);
		nameError = !needsName ? '' : projectNameError(name) || (name === from ? 'Choose another name than the project you clone.' : '');
		if (envError || nameError) {
			const problems = [
				...(envError ? [{ id: 'f-env', text: `Name of the environment: ${envError}` }] : []),
				...(nameError ? [{ id: 'f-to', text: `Name of the new project: ${nameError}` }] : [])
			];
			return void (await fail(`${asEnv ? 'The environment was not added' : 'The project was not cloned'}. Fix the problem and try again.`, problems));
		}
		error = null;
		links = [];
		busy = true;
		status = asEnv ? 'Adding the environment…' : 'Cloning the project…';
		try {
			done = asEnv
				? await runAction<Created>('environments.create', { project: from, name: env, secrets, ...(tooLong ? { project_name: name } : {}), ...(source !== PRODUCTION ? { from: source } : {}), ...(accept && shared.length ? { accept_shared: shared } : {}) })
				: await runAction<Cloned>('projects.clone', { from, to: name, secrets });
			status = `The project ${done.project} was created. Nothing is deployed yet.`;
			await tick();
			document.getElementById('cloned-title')?.focus();
		} catch (e) {
			status = '';
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			const field = asEnv && !tooLong ? { id: 'f-env', text: 'Go to the name of the environment' } : { id: 'f-to', text: 'Go to the name' };
			const asked = asEnv ? acceptNames(e.message) : [];
			if (asked.length) {
				shared = asked;
				accept = false;
				return void (await fail('The environment was not added. Read the question above the button.', [{ id: 'f-accept', text: 'Go to the question' }]));
			}
			await fail(mutationMessage(e), e.status === 409 && e.code !== 'server_agent_old' ? [field] : []);
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>{asEnv ? 'Add an environment' : 'Clone a project'} · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb">
	<ol class={['crumbs', from && 'onbar']}>
		<li><a href="/projects">Projects</a></li>
		{#if asEnv && from}<li><a href="/services/environments?project={encodeURIComponent(from)}">Environments of {from}</a></li>{/if}
		<li><span aria-current="page">{asEnv ? 'Add an environment' : 'Clone a project'}</span></li>
	</ol>
</nav>
<div class="head"><div><PageHeading>{asEnv ? `Add an environment to ${from || 'a project'}` : `Clone ${from || 'a project'}`}</PageHeading></div></div>

<Alerts {error} {links} {status} bind:this={alerts} />

{#if done}
	<Card id="cloned" title="{done.project} was created" subpage>
		<div class="cardtext">
			{#if done.environment_of}<p>It is the {done.environment} environment of {done.environment_of}.</p>{/if}
			<p>Nothing is deployed yet. Read what was left out or changed, set what is missing, then deploy each service.</p>
			{#each notesOf(done.project) as n (n.text)}<p><StatusIcon name="warn" /> <strong>{done.project}:</strong> {n.text}</p>{/each}
			{#each done.services ?? [] as s (s)}
				<h3><a href={path(s)}>{s}</a></h3>
				{#if notesOf(s).length}
					<ul>
						{#each notesOf(s) as n (n.text)}<li>{n.text}</li>{/each}
					</ul>
				{:else}
					<p class="hint">Nothing was left out or changed here.</p>
				{/if}
			{/each}
			<p class="actions">
				{#if done.environment_of}<a class="primary" href="/services/environments?project={encodeURIComponent(done.environment_of)}">See the environments</a>{:else}<a class="primary" href="/services">Go to Services</a>{/if}
			</p>
		</div>
	</Card>
{:else if !from}
	<Empty icon="overview"><p>Choose the project first: open Services and use “Environments” under it.</p><p><a class="button" href="/services">Go to Services</a></p></Empty>
{:else}
	<form novalidate onsubmit={submit} class="narrow" aria-busy={busy} data-hold={busy}>
		<Card id="clone" title={asEnv ? 'New environment' : 'New project'} landmark={false}>
			{#if asEnv}
				<p>Makes a standing environment of {from}, for example staging: a new project with the same services, settings and variables. Volumes start empty, databases get new passwords, and nothing is deployed until you deploy it.</p>
				<p class="hint">Not copied: data, domains, public ports, host folders, webhooks, visitor logins and histories. Jobs and automatic deploys are switched off. Alert channels that list {from} also get the new environment's alerts.</p>
				{#if quick.length}
					<div class="actions quick" role="group" aria-label="Quick choices for the name">
						{#each quick as n (n)}<button type="button" aria-pressed={envName === n} onclick={() => ((envName = n), (envError = ''))}>{n}</button>{/each}
					</div>
				{/if}
				<Field id="f-env" label="Name of the environment" bind:value={envName} autocomplete="off" maxlength={20} error={envError} hint="For example staging. The apps see it as SD_ENV." />
				{#if tooLong}
					<Field id="f-to" label="Name of the new project" bind:value={to} autocomplete="off" error={nameError} hint="{derivedName} is over 30 characters: give a shorter name." />
				{:else}
					<p data-testid="resulting-name">The new project is called <strong>{derivedName || `${from}-…`}</strong>.</p>
				{/if}
				{#if sourcesError}<p class="hint">The environments of {from} could not be loaded ({sourcesError}): production is copied.</p>{/if}
				{#if sources.length}
					<div class="field">
						<label for="f-source">Copy from</label>
						<select id="f-source" bind:value={source}>
							<option value={PRODUCTION}>production ({from})</option>
							{#each sources as s (s.name)}<option value={s.environment}>{s.environment} ({s.name})</option>{/each}
						</select>
					</div>
				{/if}
			{:else}
				<p>Makes a new project with the same services, settings and variables, on its own: it is not an environment of {from}. Volumes start empty, databases get new passwords, and nothing is deployed until you deploy it.</p>
				<p class="hint">Not copied: data, domains, public ports, host folders, webhooks, visitor logins and histories. Jobs and automatic deploys are switched off in the copy.</p>
				<Field id="f-to" label="Name of the new project" bind:value={to} autocomplete="off" error={nameError} hint="Lowercase letters, digits and -, for example {from}-copy." />
			{/if}
			<fieldset>
				<legend>Secret variables and files</legend>
				<div class="choices">
					<div class="choice">
						<input type="radio" name="secrets" id="sec-names" value="names" bind:group={secrets} aria-describedby="sec-names-h" />
						<label for="sec-names">Leave them out and list their names, recommended</label>
						<p class="hint" id="sec-names-h">You set new values, so the copy cannot reach the services the original uses.</p>
					</div>
					<div class="choice">
						<input type="radio" name="secrets" id="sec-copy" value="copy" bind:group={secrets} aria-describedby="sec-copy-h" />
						<label for="sec-copy">Copy them</label>
						<p class="hint" id="sec-copy-h">The copy then uses the same accounts as the original, such as its payment or mail service and any database outside this project. What the copy does there is real.</p>
					</div>
				</div>
			</fieldset>
			{#if asEnv && shared.length}
				<label class="accept">
					<input id="f-accept" type="checkbox" bind:checked={accept} />
					<span>Use production's database in the new environment through these project variables: {shared.join(', ')}. What it writes there is real.</span>
				</label>
			{/if}
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{#if asEnv}{busy ? 'Adding…' : 'Add environment…'}{:else}{busy ? 'Cloning…' : 'Clone…'}{/if}</button>
				<a class="button" href={asEnv ? `/services/environments?project=${encodeURIComponent(from)}` : '/services'}>Cancel</a>
			</div>
		</Card>
	</form>
{/if}


<style>
	/* A name of 30 characters has no place to break: the heading and the form's text may break anywhere at 320 px. */
	.head > div {
		min-width: 0;
	}
	.head :global(h1),
	.narrow {
		overflow-wrap: anywhere;
	}
	.quick {
		margin: 0 0 0.75rem;
	}
	.quick button[aria-pressed='true'] {
		border-color: var(--text);
		font-weight: 700;
	}
	h3 {
		margin: 1.25rem 0 0.25rem;
		font-size: 1rem;
	}
	h3 a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	li {
		overflow-wrap: anywhere;
	}
	.accept {
		display: flex;
		align-items: flex-start;
		gap: 0.625rem;
		min-height: var(--target);
		margin-bottom: 0.875rem;
	}
</style>
