<script lang="ts">
	import { page } from '$app/state';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	// Deploy a Compose stack (plan 0008): paste or upload a file, check it (every refused key is listed with its
	// reason), then apply it. Values come only from the variables below; secret ones become secret variables.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../lib/api';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import ComposeDiff from '../../../lib/ComposeDiff.svelte';
	import Field from '../../../lib/Field.svelte';
	import NewKinds from '../../../lib/NewKinds.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';
	import { choiceWords, COMPOSE_DOCS_URL, FOLDER_DATA_DOCS_URL, settingWords, type StackCheck, type StackDeploy } from '../../../lib/databases';
	import { looksSecret, parseDotenv } from '../../../lib/dotenv';
	import { listNotice } from '../../../lib/flow.svelte';

	type Var = { key: number; name: string; value: string; secret: boolean };
	let project = $state(page.url.searchParams.get('project') ?? '');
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
	// The answers to the conflicts of the last check, and the web ports chosen for services that publish several.
	let choices: Record<string, string> = $state({});
	let webPorts: Record<string, number> = $state({});
	let portsOf = $state(''); // the file they were chosen for: in another one they may name nothing

	// The pasted lines of the env files the last check listed, by name. They stay in this page only.
	let pasted: Record<string, { text: string; secret: Record<string, boolean> }> = $state({});
	const read = (path: string) => parseDotenv(pasted[path]?.text ?? '');
	const isSecret = (path: string, v: { name: string; value: string }) => pasted[path]?.secret[v.name] ?? looksSecret(v.name, v.value);
	// The server names the files, after variables and with the path cleaned, so only the last check says which pastes to send.
	const listed = () => (check?.env_files ?? []).map((f) => f.path);
	const envFiles = () =>
		Object.entries(pasted)
			.filter(([path, p]) => p.text.trim() && listed().includes(path))
			.map(([path]) => ({ path, variables: read(path).vars.map((v) => ({ name: v.name, value: v.value, secret: isSecret(path, v) })) }));
	function setPasted(path: string, text: string) {
		pasted[path] = { text, secret: pasted[path]?.secret ?? {} };
	}

	onMount(() => setStepUpHandler(() => stepUp!.ask(`to deploy the stack ${project.trim()}`, 'Deploy')));
	onDestroy(() => setStepUpHandler(undefined));

	const input = () => ({ project: project.trim(), file, variables: vars.filter((v) => v.name.trim()).map((v) => ({ name: v.name.trim(), value: v.value, secret: v.secret })), env_files: envFiles(), web_ports: Object.entries(portsOf === file ? webPorts : {}).map(([service, container_port]) => ({ service, container_port })) });
	const fingerprint = () => {
		const i = input();
		return JSON.stringify({ ...i, variables: i.variables.map((v) => [v.name, v.secret]), env_files: i.env_files.map((f) => [f.path, f.variables.map((v) => [v.name, v.secret])]) });
	};

	async function addVar() {
		const k = nextKey++;
		vars = [...vars, { key: k, name: '', value: '', secret: false }];
		await tick();
		document.getElementById(`v-name-${k}`)?.focus();
	}
	async function removeVar(k: number) {
		const at = vars.findIndex((v) => v.key === k);
		vars = vars.filter((v) => v.key !== k);
		status = 'Variable removed.';
		await tick();
		const next = vars[at] ?? vars[at - 1];
		document.getElementById(next ? `v-name-${next.key}` : 'add-var')?.focus();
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
		const bad = listed().find((path) => read(path).problems.length);
		if (bad) {
			alert = `Some lines pasted for ${bad} cannot be read. Fix them first.`;
			await tick();
			document.getElementById(`env-${(check?.env_files ?? []).findIndex((f) => f.path === bad)}`)?.focus();
			return;
		}
		busy = true;
		status = 'Checking…';
		try {
			// An answer stays only while it is about the same values; one about a hidden value only while nothing at all changed.
			const before = new Map(choosable.map((c) => [c.key, { about: c.about, use: choices[c.key] }]));
			const sent = input();
			check = await runAction<StackCheck>('compose.check', sent);
			// The check may list other files than the one before it did (a line renamed, commented out or back again): ask once more with those.
			const names = (files: { path: string }[]) => files.map((f) => f.path).sort().join('\n');
			if (names(envFiles()) !== names(sent.env_files)) check = await runAction<StackCheck>('compose.check', input());
			// A paste for a file the stack no longer names is let go.
			if (check.ok) for (const path of Object.keys(pasted)) if (!listed().includes(path)) delete pasted[path];
			checkedFor = fingerprint();
			choices = Object.fromEntries(
				choosable.map((c) => {
					const old = before.get(c.key);
					return [c.key, old?.use && old.about === c.about ? old.use : c.conflict ? '' : 'keep'];
				})
			);
			const asked = choosable.filter((c) => c.conflict).length;
			status = check.ok ? `The file can be deployed: ${check.services.length} ${check.services.length === 1 ? 'service' : 'services'}${asked ? `, ${asked} ${asked === 1 ? 'choice' : 'choices'} to make` : ''}.` : `${check.problems.length} ${check.problems.length === 1 ? 'problem' : 'problems'} found. Nothing was changed.`;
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
		if (busy || !check?.ok) return;
		if (checkedFor !== fingerprint()) {
			alert = 'The stack changed since this check. Check it again. Nothing was changed.';
			await tick();
			alerts?.focus();
			return;
		}
		// A service that is left out needs no answer about its folders.
		const open = choosable.find((c) => !choices[c.key] && !(c.options[0] === 'empty' && choices[`${c.service}-service`] === 'keep'));
		if (open) {
			alert = open.options[0] === 'empty' ? `Say that the folder of ${open.service} at ${open.setting.slice(7)} holds only data, or change the file. Nothing was changed.` : `Choose what to keep for ${open.service}, ${settingWords(open.setting)}. Nothing was changed.`;
			await tick();
			document.getElementById(`ch-${open.key}-${open.options[0]}`)?.focus();
			return;
		}
		busy = true;
		alert = null;
		status = 'Deploying…';
		try {
			const out = await withStepUp(() => runAction<StackDeploy>('compose.deploy', { ...input(), deploy: deployNow, digest: check!.digest, choices: choosable.filter((c) => choices[c.key]).map((c) => ({ service: c.service, setting: c.setting, use: choices[c.key] })) }));
			const notes = out.services.filter((s) => s.note).map((s) => `${s.service}: ${s.note}.`);
			listNotice.message = [`Stack ${project.trim()}: ${out.notice}`, ...notes].join(' ');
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
	const short = (service: string) => service.slice(service.indexOf('/') + 1);
	// What the person can decide: every conflict, and a kept setting that the file could still take.
	const choosable = $derived(
		(check?.services ?? []).flatMap((s) => s.changes.filter((c) => c.options?.length).map((c) => ({ key: `${short(s.service)}-${c.setting}`, service: short(s.service), setting: c.setting, options: c.options ?? [], conflict: c.kind === 'conflict', about: JSON.stringify([c.options, c.app, c.file, c.note, c.secret ? check?.digest : null]) })))
	);
	function chooseWebPort(service: string, port: number) {
		// Only kept: a select answers every arrow key, so the person checks when they are done.
		webPorts = { ...(portsOf === file ? webPorts : {}), [service]: port };
		portsOf = file;
	}
	function stateWords(s: StackCheck['services'][number]) {
		if (s.exists) {
			if (s.changes.length) return 'exists, compared below';
			// "Unchanged" only for what was compared in full: the view of what the file changes says so.
			return check?.diff?.unchanged.includes(short(s.service)) ? 'unchanged' : 'exists, no setting to apply';
		}
		const gone = s.changes.find((c) => c.setting === 'service');
		return !gone ? 'created' : gone.kind === 'keep' ? 'left out' : 'was deleted';
	}
	const stale = $derived(check !== undefined && checkedFor !== fingerprint());
</script>

<svelte:head>
	<title>Compose stack · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/">Projects</a></li><li aria-current="page">Compose stack</li></ol></nav>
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
			<Field id="c-project" label="Stack name (project)" bind:value={project} error={projectError} autocomplete="off" hint="A project that was installed from a template becomes an ordinary stack: template updates stop." />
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
				<button type="button" id="add-var" onclick={addVar}>Add variable</button>
			</fieldset>
			{#each check?.env_files ?? [] as f, n (f.path)}
				{@const unread = read(f.path).problems.length > 0}
				<div class="field">
					<label for="env-{n}">Paste the lines of <code>{f.path}</code> (used by {f.services.join(', ')}{f.required ? '' : ', optional'})</label>
					<p id="env-{n}-hint" class="hint">ServerDock reads nothing from your computer or the server's disk. One NAME=value per line.</p>
					<textarea id="env-{n}" rows="5" spellcheck="false" autocomplete="off" autocapitalize="none" aria-invalid={unread ? 'true' : undefined} aria-describedby={unread ? `env-${n}-hint env-${n}-errors` : `env-${n}-hint`} value={pasted[f.path]?.text ?? ''} oninput={(e) => setPasted(f.path, e.currentTarget.value)}></textarea>
					<ul class="rows" role="list" id="env-{n}-errors">
						{#each read(f.path).problems as p (p.line)}<li><span class="error">Line {p.line}: {p.text}</span></li>{/each}
					</ul>
					<ul class="rows" role="list">
						{#each read(f.path).vars as v (v.name)}
							<li><label class="chk"><input type="checkbox" checked={isSecret(f.path, v)} onchange={(e) => (pasted[f.path].secret[v.name] = e.currentTarget.checked)} /> <code>{v.name}</code> is secret</label></li>
						{/each}
					</ul>
				</div>
			{/each}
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
						{#each check.problems as p, i (i)}
							<li><span aria-hidden="true">✕</span> <code>{p.path}</code>: {p.reason}</li>
						{/each}
					</ul>
				{:else}
					<ul class="rows" role="list">
						{#each check.services as s, si (s.service)}
							{@const name = short(s.service)}
							<li>
								<strong>{s.service}</strong> ({stateWords(s)}): <code>{s.image}</code>{#if s.container_port}, port {s.container_port}{/if}{#if s.public_port}, published on {s.public_port}{/if}{#if s.volumes?.length}, volumes {s.volumes.join(', ')}{/if}{#if s.env?.length}, variables {s.env.join(', ')}{/if}{#if s.command?.length}, command <code>{JSON.stringify(s.command)}</code>{/if}{#if s.entrypoint?.length}, entrypoint <code>{JSON.stringify(s.entrypoint)}</code>{/if}{#if s.user}, user {s.user}{/if}{#if s.working_dir}, in {s.working_dir}{/if}{#if s.init}, with an init process{/if}{#if s.shm_mb}, shared memory {s.shm_mb} MB{/if}{#if s.replicas}, {s.replicas} copies{/if}{#if s.healthcheck}, waits for the health check <code>{s.healthcheck}</code>{/if}
								{#if s.published && s.published.length > 1}
									<div class="field">
										<label for="web-{name}">Web port of {s.service}</label>
										<select id="web-{name}" value={s.container_port} onchange={(e) => chooseWebPort(name, Number(e.currentTarget.value))}>
											{#each s.published as port (port)}<option value={port}>{port}</option>{/each}
										</select>
									</div>
								{/if}
								{#if s.changes.length}
									<ul>
										{#each s.changes as c, ci (c.setting)}
											{@const key = `${name}-${c.setting}`}
											<li>
												{#snippet values()}
													{#if c.secret}{c.note}{c.note === 'the value differs' ? ' (not shown)' : ''}{:else if c.setting !== 'service' && c.setting !== 'source'}on the app: <code>{c.app || 'not set'}</code>, in the file: <code>{c.file || 'not set'}</code>{/if}
												{/snippet}
												{#if c.options?.[0] === 'empty'}
													<fieldset aria-describedby="about-{si}-{ci}">
														<legend>{s.service}: folder <code>{c.file}</code> at <code>{c.setting.slice(7)}</code></legend>
														<p id="about-{si}-{ci}">{c.note}</p>
														{#if c.note?.startsWith('A new volume')}<p><a href={FOLDER_DATA_DOCS_URL}>How to copy your folder's data into it after the deploy</a></p>{/if}
														<label class="chk"><input type="checkbox" id="ch-{key}-empty" checked={choices[key] === 'empty'} onchange={(e) => (choices[key] = e.currentTarget.checked ? 'empty' : '')} /> It holds only data: use a volume</label>
													</fieldset>
												{:else if c.options?.length}
													<fieldset aria-describedby="about-{si}-{ci}">
														<legend>{s.service}, {settingWords(c.setting)}: choose</legend>
														<p id="about-{si}-{ci}">{@render values()} {c.note && !c.secret ? c.note : ''}</p>
														{#each c.options ?? [] as use (use)}
															<label class="chk"><input type="radio" id="ch-{key}-{use}" name="ch-{key}" value={use} bind:group={choices[key]} /> {choiceWords(c.setting, use, c.note)}</label>
														{/each}
													</fieldset>
												{:else}
													<strong>{settingWords(c.setting)}</strong>: {c.kind === 'change' ? "the file's value is used" : 'stays as it is'}. {@render values()} {c.note && !c.secret ? c.note : ''}
												{/if}
											</li>
										{/each}
									</ul>
								{/if}
							</li>
						{/each}
					</ul>
					{#if check.kept?.length}<p>Left as they are (not in the file): {check.kept.join(', ')}.</p>{/if}
					{#if check.ports.length}
						<h3>Ports that are not opened</h3>
						<p class="hint">After the deploy, open the ones you want on the Ports card of the service.</p>
						<ul class="rows" role="list">
							{#each check.ports as p, i (i)}
								<li>{p.service}: {p.protocol.toUpperCase()} {p.host_ip ? `${p.host_ip}:` : ''}{p.published || 'no port'} to container port {p.container_port}. {p.why}.{p.free ? ` Try port ${p.free}.` : ''}</li>
							{/each}
						</ul>
					{/if}
					{#if check.notes.length}
						<h3>Keys without effect, or changed</h3>
						<ul class="rows" role="list">
							{#each check.notes.filter((n) => n.path !== '(view)') as n, i (i)}<li><code>{n.path}</code>: {n.text}</li>{/each}
						</ul>
					{/if}
					{@const unread = check.notes.find((n) => n.path === '(view)')}
					{#if check.diff}
						<details class="more">
							<summary>What changes in the Compose file</summary>
							<ComposeDiff diff={check.diff} />
						</details>
					{:else if unread}
						<p><StatusIcon name="warn" /> What changes in the Compose file is not shown: {unread.text}</p>
					{/if}
					<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Queue a deploy of every service</label>
					<p class="hint">You may be asked for a code from your authenticator app, because the stack sets storage.</p>
					{#if stale}<p><StatusIcon name="warn" /> The stack changed since this check. Check it again before deploying.</p>{/if}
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
	fieldset {
		margin: 0.25rem 0;
		min-width: 0;
	}
	h3 {
		font-size: 1rem;
		margin: 1rem 0 0.25rem;
	}
	/* app.css lays a row out as a grid of three: these rows are running text. */
	.stack .rows > li {
		display: block;
		overflow-wrap: anywhere;
	}
	.panel-pad {
		padding: 1rem 1.125rem 1.125rem;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
