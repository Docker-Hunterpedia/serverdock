<script lang="ts">
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	// Deploy a Compose stack (plan 0008): paste or upload a file, check it (every refused key is listed with its
	// reason), then apply it. Values come only from the variables below; secret ones become secret variables.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../lib/api';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import Field from '../../../lib/Field.svelte';
	import NewKinds from '../../../lib/NewKinds.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';
	import { COMPOSE_DOCS_URL, type StackCheck, type StackDeploy } from '../../../lib/databases';
	import { listNotice } from '../../../lib/flow.svelte';

	type Var = { key: number; name: string; value: string; secret: boolean };
	let project = $state('');
	let file = $state('');
	let vars: Var[] = $state([]);
	let nextKey = 1;
	let deployNow = $state(true);
	let check: StackCheck | undefined = $state();
	let checkedFor = $state('');
	let status = $state('');
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let busy = $state(false);
	let projectError = $state('');

	onMount(() => setStepUpHandler(() => stepUp!.ask(`to deploy the stack ${project.trim()}`, 'Deploy')));
	onDestroy(() => setStepUpHandler(undefined));

	const input = () => ({ project: project.trim(), file, variables: vars.filter((v) => v.name.trim()).map((v) => ({ name: v.name.trim(), value: v.value, secret: v.secret })) });
	const fingerprint = () => JSON.stringify({ ...input(), variables: input().variables.map((v) => [v.name, v.secret]) });

	async function addVar() {
		const k = nextKey++;
		vars = [...vars, { key: k, name: '', value: '', secret: false }];
		await tick();
		document.getElementById(`v-name-${k}`)?.focus();
	}
	function removeVar(k: number) {
		vars = vars.filter((v) => v.key !== k);
		status = 'Variable removed.';
	}

	async function upload(e: Event) {
		const f = (e.target as HTMLInputElement).files?.[0];
		if (!f) return;
		if (f.size > 64 * 1024) {
			alert = 'The file is over 64 KiB.';
			return;
		}
		file = await f.text();
		status = `${f.name} loaded into the editor.`;
	}

	function validProject(): boolean {
		projectError = /^[a-z][a-z0-9]*(-[a-z0-9]+)*$/.test(project.trim()) && project.trim().length <= 30 ? '' : 'A lowercase letter first, then lowercase letters, digits and single hyphens (30 at most).';
		return projectError === '';
	}

	async function runCheck(e?: SubmitEvent) {
		e?.preventDefault();
		if (busy) return;
		alert = null;
		if (!validProject() || !file.trim()) {
			alert = !file.trim() ? 'Paste or upload a Compose file first.' : `Stack name: ${projectError}`;
			await tick();
			alerts?.focus();
			return;
		}
		busy = true;
		status = 'Checking…';
		try {
			check = await runAction<StackCheck>('compose.check', input());
			checkedFor = fingerprint();
			status = check.ok ? `The file can be deployed: ${check.services.length} ${check.services.length === 1 ? 'service' : 'services'}.` : `${check.problems.length} ${check.problems.length === 1 ? 'problem' : 'problems'} found. Nothing was changed.`;
			await tick();
			document.getElementById('result-title')?.focus();
		} catch (err) {
			status = '';
			alert = err instanceof ApiError ? err.message : 'The check could not run.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}

	async function deploy() {
		if (busy || !check?.ok || checkedFor !== fingerprint()) return;
		busy = true;
		alert = null;
		status = 'Deploying…';
		try {
			const out = await withStepUp(() => runAction<StackDeploy>('compose.deploy', { ...input(), deploy: deployNow }));
			listNotice.message = `Stack ${project.trim()}: ${out.notice}`;
			await goto('/services');
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was changed.';
				return;
			}
			alert = err instanceof ApiError ? err.message : 'The stack could not be deployed.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
	const stale = $derived(check !== undefined && checkedFor !== fingerprint());
</script>

<svelte:head>
	<title>Compose stack · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/services">Services</a></li><li aria-current="page">Compose stack</li></ol></nav>
<div class="head">
	<div>
		<PageHeading>Deploy a Compose stack</PageHeading>
		<p class="sub">Each Compose service becomes a ServerDock service in one project. <a href={COMPOSE_DOCS_URL}>What is supported</a></p>
	</div>
</div>

<NewKinds current="compose" />

<Alerts error={alert} {status} bind:this={alerts} />

<div class="stack narrow">
	<Card id="stack" title="The stack">
		<form onsubmit={runCheck} novalidate>
			<Field id="c-project" label="Stack name (project)" bind:value={project} error={projectError} autocomplete="off" />
			<div class="field">
				<label for="c-file">Compose file</label>
				<p id="c-file-hint" class="hint">YAML, at most 64 KiB. Never put secret values in it: use a secret variable and write ${'{'}NAME{'}'}.</p>
				<textarea id="c-file" bind:value={file} rows="14" spellcheck="false" autocomplete="off" aria-describedby="c-file-hint"></textarea>
			</div>
			<div class="field">
				<label for="c-upload">Or upload a file</label>
				<input id="c-upload" type="file" accept=".yml,.yaml,text/yaml,application/yaml" onchange={upload} />
			</div>
			<fieldset class="vars">
				<legend>Variables</legend>
				<p class="hint">The only values the file can use. ServerDock never reads its own environment.</p>
				{#each vars as v (v.key)}
					<div class="var" role="group" aria-label="Variable {v.name || 'without a name'}">
						<div class="field"><label for="v-name-{v.key}">Name</label><input id="v-name-{v.key}" bind:value={v.name} autocomplete="off" spellcheck="false" /></div>
						<div class="field"><label for="v-val-{v.key}">Value</label><input id="v-val-{v.key}" type={v.secret ? 'password' : 'text'} bind:value={v.value} autocomplete="off" spellcheck="false" /></div>
						<label class="chk"><input type="checkbox" bind:checked={v.secret} /> Secret</label>
						<button type="button" onclick={() => removeVar(v.key)}>Remove<span class="sr"> variable {v.name}</span></button>
					</div>
				{/each}
				<button type="button" onclick={addVar}>Add variable</button>
			</fieldset>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Check the file</button>
			</div>
		</form>
	</Card>

	{#if check}
		<section class="panel" aria-labelledby="result-title">
			<div class="panel-pad">
				<h2 id="result-title" tabindex="-1">{check.ok ? 'Ready to deploy' : 'Refused'}</h2>
				{#if stale}<p><StatusIcon name="warn" /> The stack changed since this check. Check it again before deploying.</p>{/if}
				{#if !check.ok}
					<ul class="rows" role="list">
						{#each check.problems as p (p.path + p.reason)}
							<li><span aria-hidden="true">✕</span> <code>{p.path}</code>: {p.reason}</li>
						{/each}
					</ul>
				{:else}
					<ul class="rows" role="list">
						{#each check.services as s (s.service)}
							<li>
								<strong>{s.service}</strong> ({s.exists ? 'updated' : 'created'}): <code>{s.image}</code>{#if s.container_port}, port {s.container_port}{/if}{#if s.public_port}, published on {s.public_port}{/if}{#if s.volumes?.length}, volumes {s.volumes.join(', ')}{/if}{#if s.env?.length}, variables {s.env.join(', ')}{/if}
							</li>
						{/each}
					</ul>
					{#if check.kept?.length}<p>Left as they are (not in the file): {check.kept.join(', ')}.</p>{/if}
					<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Queue a deploy of every service</label>
					<p class="hint">Your next step is a fresh authenticator code, because the stack sets storage.</p>
					<div class="actions">
						<button type="button" class="primary" onclick={deploy} aria-disabled={busy || stale ? 'true' : undefined}>Deploy the stack</button>
					</div>
				{/if}
			</div>
		</section>
	{/if}
</div>

<StepUpDialog bind:this={stepUp} />

<style>
	textarea {
		display: block;
		width: 100%;
		min-height: calc(var(--target) * 4);
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		font-size: 0.9375rem;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		resize: vertical;
	}
	input[type='file'] {
		min-height: var(--target);
		max-width: 100%;
	}
	.vars {
		border: 0;
		padding: 0;
		margin: 0 0 1rem;
	}
	.vars legend {
		font-weight: 600;
		padding: 0;
	}
	.var {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: 0 0.75rem;
		margin-bottom: 0.5rem;
	}
	.var .field {
		flex: 1 1 10rem;
		min-width: 0;
	}
	.var .field input {
		width: 100%;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.panel-pad {
		padding: 1rem 1.125rem 1.125rem;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
