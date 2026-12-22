<script lang="ts">
	// Clone a project (plan 0038, track F): the same services under a new name. Nothing is deployed, and the answer lists
	// what was left out or changed, so the person knows what to set before the first deploy.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import { mutationMessage, servicePath } from '../../../../lib/services';

	type Cloned = components['schemas']['ProjectsCloneOutput'];
	const from = $derived(page.url.searchParams.get('project') ?? '');
	let to = $state('');
	let secrets: 'names' | 'copy' = $state('names');
	let nameError = $state('');
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let done: Cloned | undefined = $state();
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	onMount(() => setStepUpHandler(() => stepUp!.ask(`to clone the project ${from}`, 'Clone')));
	onDestroy(() => setStepUpHandler(undefined));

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
		const name = to.trim();
		nameError = !/^[a-z][a-z0-9-]{0,29}$/.test(name) || name.endsWith('-') ? 'Use 1 to 30 lowercase letters, digits or -, starting with a letter.' : name === from ? 'Choose another name than the project you clone.' : '';
		if (nameError) return void (await fail('The project was not cloned. Fix the problem and try again.', [{ id: 'f-to', text: `Name of the new project: ${nameError}` }]));
		error = null;
		links = [];
		busy = true;
		status = 'Cloning the project…';
		try {
			done = await withStepUp(() => runAction<Cloned>('projects.clone', { from, to: name, secrets }));
			status = `The project ${done.project} was created. Nothing is deployed yet.`;
			await tick();
			document.getElementById('cloned-title')?.focus();
		} catch (e) {
			status = e instanceof Cancelled ? 'Cancelled. Nothing was created.' : '';
			if (e instanceof Cancelled) return;
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			await fail(mutationMessage(e), e.status === 409 ? [{ id: 'f-to', text: 'Go to the name' }] : []);
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Clone a project · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb">
	<ol class="crumbs">
		<li><a href="/services">Services</a></li>
		<li><span aria-current="page">Clone a project</span></li>
	</ol>
</nav>
<div class="head"><div><PageHeading>Clone {from || 'a project'}</PageHeading></div></div>

<Alerts {error} {links} {status} bind:this={alerts} />

{#if done}
	<Card id="cloned" title="{done.project} was created" subpage>
		<div class="cardtext">
			<p>Nothing is deployed yet. Read what was left out or changed, set what is missing, then deploy each service.</p>
			{#each notesOf(done.project) as n (n.text)}<p><StatusIcon name="warn" /> <strong>{done.project}:</strong> {n.text}</p>{/each}
			{#each done.services as s (s)}
				<h3><a href={path(s)}>{s}</a></h3>
				{#if notesOf(s).length}
					<ul>
						{#each notesOf(s) as n (n.text)}<li>{n.text}</li>{/each}
					</ul>
				{:else}
					<p class="hint">Nothing was left out or changed here.</p>
				{/if}
			{/each}
			<p class="actions"><a class="primary" href="/services">Go to Services</a></p>
		</div>
	</Card>
{:else if !from}
	<p>Choose the project first: open <a href="/services">Services</a> and use “Clone project” under it.</p>
{:else}
	<form novalidate onsubmit={submit} class="narrow" aria-busy={busy}>
		<Card id="clone" title="New project" landmark={false}>
			<p>Makes a new project with the same services, settings and variables, for example a staging copy. Volumes start empty, databases get new passwords, and nothing is deployed until you deploy it.</p>
			<p class="hint">Not copied: data, domains, public ports, host folders, webhooks, visitor logins and histories. Jobs and automatic deploys are switched off in the copy.</p>
			<Field id="f-to" label="Name of the new project" bind:value={to} autocomplete="off" error={nameError} hint="Lowercase letters, digits and -, for example {from}-staging." />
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
			<p class="hint">You may be asked for a fresh authenticator code.</p>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Cloning…' : 'Clone…'}</button>
				<a class="button" href="/services">Cancel</a>
			</div>
		</Card>
	</form>
{/if}

<StepUpDialog bind:this={stepUp} />

<style>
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
</style>
