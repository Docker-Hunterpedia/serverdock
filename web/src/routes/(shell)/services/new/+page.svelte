<script lang="ts">
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import EnvironmentPick from '../../../../lib/EnvironmentPick.svelte';
	import type { ProjectRef } from '../../../../lib/environments';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import EnvEditor from '../../../../lib/EnvEditor.svelte';
	import Field from '../../../../lib/Field.svelte';
	import NewKinds from '../../../../lib/NewKinds.svelte';
	import { getGithubStatus } from '../../../../lib/builds';
	import { checkRows, createVars, envFieldId, hasProblems, mapServerError, type EnvRow, type RowErrors } from '../../../../lib/env';
	import { created } from '../../../../lib/flow.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import { listServers, refusalText, statusMark, type ServerRow } from '../../../../lib/servers';
	import {
		SEC6_DOCS_URL,
		actionMessage,
		appAddress,
		deployPath,
		listProjectRefs,
		listServices,
		panelHost,
		servicePath,
		sharesPanelDraft,
		suggestedPort,
		type CreateInput,
		type CreateOutput
	} from '../../../../lib/services';

	let project = $state('default');
	let name = $state('');
	let image = $state('');
	// Image or git (?from=git): the same form, so what was typed stays when the kind is changed.
	// A static site (?from=static) takes its files from either of the two.
	const site = $derived(page.url.searchParams.get('from') === 'static');
	let siteFrom = $state('git');
	const git = $derived(site ? siteFrom === 'git' : page.url.searchParams.get('from') === 'git');
	let dir = $state('');
	let spa = $state(false);
	let repo = $state('');
	let branch = $state('main');
	let viaApp = $state(false);
	let appConnected = $state(false);
	$effect(() => {
		if (git) getGithubStatus().then((g) => (appConnected = g.connected), () => {}); // only offers one more choice
	});
	let containerPort = $state('');
	let publicPort = $state('');
	let domain = $state('');
	let healthKind: 'tcp' | 'http' | 'running' | undefined = $state(); // undefined: follows the port field until chosen
	let healthPath = $state('/');
	let strategy = $state('blue_green');
	let timeoutS = $state('');
	let passes = $state('');
	let drainS = $state('');
	let graceS = $state('');
	let advancedOpen = $state(false);
	// The optional variables of the new service (saved with it as version 1). Nothing here is saved before Create.
	let envRows: EnvRow[] = $state([]);
	let envOpen = $state(false);
	let envErrors: Record<number, RowErrors> = $state({});
	let envShowTyped = $state(false);

	let projects: string[] = $state([]);
	let refs: ProjectRef[] = $state([]);
	// Where each project with services runs ('local' or a server's name), and the enrolled servers to choose from.
	let projectServer: Record<string, string> = $state({});
	let remotes: ServerRow[] = $state([]);
	let serverChoice = $state('local');
	let errors: Record<string, string> = $state({});
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	onMount(async () => {
		ctrl = new AbortController();
		try {
			refs = await listProjectRefs(ctrl.signal);
			projects = refs.map((p) => p.name);
		} catch {
			/* only a convenience: the field still takes any name */
		}
		try {
			const [list, svs] = await Promise.all([listServices(ctrl.signal), listServers(ctrl.signal)]);
			projectServer = Object.fromEntries(list.map((x) => [x.project, x.server || 'local']));
			remotes = svs.servers.filter((x) => x.kind !== 'local' && x.state === 'enrolled' && x.status !== 'revoked');
		} catch {
			/* without them the form is the one for this server: the server is still the authority */
		}
	});
	onDestroy(() => ctrl?.abort());

	const suggestion = $derived(git ? undefined : suggestedPort(image));
	const effectiveKind = $derived(healthKind ?? (containerPort.trim() ? 'tcp' : 'running'));
	const publicNumber = $derived(/^\d+$/.test(publicPort.trim()) ? Number(publicPort.trim()) : null);
	const host = panelHost();
	// An existing project (one with services) keeps its server for good; a new name may choose one. The select shows only when a
	// server is enrolled and the name is new.
	const existingServer = $derived(projectServer[project.trim()]);
	const chooseServer = $derived(!git && !site && remotes.length > 0 && existingServer === undefined);
	const targetServer = $derived(existingServer !== undefined ? existingServer : chooseServer ? serverChoice : 'local');
	const onRemote = $derived(targetServer !== 'local');
	const targetRow = $derived(remotes.find((r) => r.name === targetServer));
	const serverNote = $derived(onRemote ? refusalText(targetServer, targetRow?.status) : '');

	// Each field's id (without "f-") and the name the error summary uses for it.
	const FIELDS: Record<string, [string, string]> = {
		project: ['project', 'Project'],
		server: ['server', 'Server'],
		name: ['name', 'Name'],
		image: ['image', 'Image'],
		repo: ['repo', 'Repository address'],
		branch: ['branch', 'Branch'],
		containerPort: ['container-port', 'Port your app listens on'],
		publicPort: ['public-port', 'Public port'],
		domain: ['domain', 'Domain'],
		healthPath: ['health-path', 'Health check path'],
		timeoutS: ['timeout', 'Health timeout'],
		passes: ['passes', 'Health passes'],
		drainS: ['drain', 'Drain time'],
		graceS: ['grace', 'Stop grace'],
		dir: ['dir', 'Folder with the files']
	};

	const HEALTH = [
		['tcp', 'TCP: the port accepts connections'],
		['http', 'HTTP: a path answers with success'],
		['running', 'Stays running: no port check']
	] as const;

	const PROJECT_SERVER_HINT = 'A project’s server is fixed. If all its services are deleted, the name can be used again on another server.';

	function int(v: string, lo: number, hi: number): number | 'bad' | undefined {
		const t = v.trim();
		if (t === '') return undefined;
		if (!/^\d{1,5}$/.test(t)) return 'bad';
		const n = Number(t);
		return n < lo || n > hi ? 'bad' : n;
	}

	/** Checks what the browser can check; the server stays the authority and its answers are mapped back to fields. */
	function validate(): { input?: CreateInput; errs: Record<string, string>; env?: ReturnType<typeof checkRows> } {
		const errs: Record<string, string> = {};
		for (const [key, v] of [['project', project], ['name', name]])
			if (!/^[a-z][a-z0-9-]{0,29}$/.test(v.trim()) || v.trim().endsWith('-')) errs[key] = 'Use 1 to 30 lowercase letters, digits or -, starting with a letter.';
		if (git) {
			if (!/^https:\/\/[^\s/@]+\/\S+$/.test(repo.trim())) errs.repo = 'Enter the address as https://host/owner/repo, with no user name or token in it.';
			if (!branch.trim()) errs.branch = 'Enter the branch to build.';
		} else if (!image.trim()) errs.image = 'Enter the image to run, for example nginx:1.27.';
		if (site && !dir.trim()) errs.dir = 'Enter the folder that holds index.html.';
		else if (site && !git && !dir.trim().startsWith('/')) errs.dir = 'A folder of an image starts with /, for example /usr/share/nginx/html.';
		const cp = site ? undefined : int(containerPort, 1, 65535);
		if (cp === 'bad') errs.containerPort = 'Enter a port from 1 to 65535, or leave it empty.';
		const pp = onRemote ? undefined : int(publicPort, 1024, 65535);
		if (pp === 'bad' || pp === 80 || pp === 443) errs.publicPort = 'Enter a port from 1024 to 65535 (not 80 or 443), or leave it empty.';
		else if (pp !== undefined && cp === undefined && !site) errs.publicPort = 'A public port needs the port your app listens on. Fill that in first.';
		const dom = onRemote ? '' : domain.trim().toLowerCase();
		if (dom && cp === undefined && !site) errs.containerPort = 'A domain needs the port your app listens on. Fill that in first, or leave the domain empty.';
		else if (dom && (dom.length > 253 || !dom.includes('.') || /\s|\//.test(dom))) errs.domain = 'Enter a domain name such as shop.example.com, or leave it empty.';
		const num = (key: string, v: string, lo: number, hi: number, what = 'number of seconds') => {
			const n = int(v, lo, hi);
			if (n === 'bad') errs[key] = `Enter a ${what} from ${lo} to ${hi}, or leave it empty.`;
			return n;
		};
		const t = num('timeoutS', timeoutS, 5, 600);
		const pa = num('passes', passes, 1, 10, 'number');
		const dr = num('drainS', drainS, 10, 300);
		const gr = num('graceS', graceS, 0, 300);
		const kind = site ? 'running' : effectiveKind;
		if (kind !== 'running' && cp === undefined) errs.containerPort = 'This health check needs the port your app listens on. Fill it in, or choose "Stays running".';
		if (kind === 'http' && !/^\/\S{0,255}$/.test(healthPath.trim())) errs.healthPath = 'Enter a path that starts with /, for example /health.';
		// A row left blank is not a variable: only filled rows are checked and sent.
		const filled = envRows.filter((r) => r.name.trim() !== '' || r.value !== '');
		const env = checkRows(filled);
		if (Object.keys(errs).length || hasProblems(env)) return { errs, env };
		const input: CreateInput = {
			project: project.trim(),
			name: name.trim(),
			image_ref: git ? '' : image.trim(),
			...(git ? { git: { repo_url: repo.trim(), branch: branch.trim(), ...(viaApp && appConnected ? { github: true } : {}) } } : {}),
			strategy,
			deploy: true,
			health: { kind, ...(kind === 'http' ? { path: healthPath.trim() } : {}), ...(typeof t === 'number' ? { timeout_s: t } : {}), ...(typeof pa === 'number' ? { passes: pa } : {}) }
		};
		if (chooseServer && serverChoice !== 'local') input.server = serverChoice;
		if (site) {
			// No container: no health check, strategy or timings.
			delete (input as Partial<CreateInput>).strategy;
			delete (input as Partial<CreateInput>).health;
			input.static = { dir: dir.trim(), spa };
		}
		if (typeof cp === 'number') input.container_port = cp;
		if (typeof pp === 'number') input.public_port = pp;
		if (dom) input.domain = dom;
		if (typeof dr === 'number') input.drain_s = dr;
		if (typeof gr === 'number') input.stop_grace_s = gr;
		if (filled.length) input.env = createVars(filled);
		return { input, errs };
	}

	/** Which field a server message is about (its text starts with the field it checked). */
	function fieldOf(msg: string): string | undefined {
		const m = msg.toLowerCase();
		if (m.startsWith('project:') || (m.startsWith('project ') && m.includes(' is on '))) return 'project';
		if (m.startsWith('server ') || m.startsWith('server:')) return 'server';
		if (m.startsWith('name:') || m.startsWith('service ') && m.includes('already exists')) return 'name';
		if (m.startsWith('image_ref:')) return 'image';
		if (m.startsWith('git:')) return 'repo';
		if (m.startsWith('static.dir')) return 'dir';
		if (m.startsWith('domain:')) return 'domain';
		if (m.startsWith('health.path')) return 'healthPath';
		if (m.includes('public port') || m.startsWith('public_port') || m.startsWith('port ') && m.includes('already used')) return 'publicPort';
		if (m.includes('container port') || m.startsWith('container_port')) return 'containerPort';
		return undefined;
	}

	async function fail(msg: string, errs: Record<string, string>, env?: ReturnType<typeof checkRows>) {
		errors = errs;
		envErrors = env?.rows ?? {};
		summary = msg;
		links = [
			...Object.keys(errs).map((k) => ({ id: k === 'server' && existingServer !== undefined ? 'f-server-fixed' : `f-${FIELDS[k][0]}`, text: `${FIELDS[k][1]}: ${errs[k]}` })),
			...(env?.summary ?? []).map((p) => ({ id: p.key === null ? 'nenv-add' : envFieldId('nenv', p.key, p.field === 'form' ? 'value' : p.field), text: p.text }))
		];
		// A field inside the closed disclosure must be reachable from the summary: it opens by itself.
		if (env && hasProblems(env)) envOpen = true;
		// A field inside the closed Advanced disclosure must be reachable from the summary.
		if (['publicPort', 'healthPath', 'timeoutS', 'passes', 'drainS', 'graceS'].some((k) => k in errs)) advancedOpen = true;
		await tick();
		alerts?.focus();
	}

	/** Typing in a field clears that field's error and aria-invalid (the summary stays until the next submit). */
	function clearError(e: Event) {
		const id = (e.target as HTMLElement | null)?.id;
		const key = Object.keys(FIELDS).find((k) => `f-${FIELDS[k][0]}` === id) ?? (id === 'f-server-fixed' ? 'server' : undefined);
		if (key && key in errors) {
			const { [key]: _gone, ...rest } = errors;
			errors = rest;
		}
	}

	/** "Use 80": the field gets the value, keeps the keyboard focus (the button is gone) and the change is announced. */
	async function usePort(port: number) {
		containerPort = String(port);
		delete errors.containerPort;
		status = `Port set to ${port}.`;
		await tick();
		document.getElementById('f-container-port')?.focus();
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		status = ''; // a stale "Port set to 80." must not sit above a new alert
		const { input, errs, env } = validate();
		if (!input) {
			const n = Object.keys(errs).length + (env?.summary.length ?? 0);
			await fail(n === 1 ? 'One field needs fixing before the service can be created.' : `${n} fields need fixing before the service can be created.`, errs, env);
			return;
		}
		busy = true;
		errors = {};
		envErrors = {};
		summary = null;
		links = [];
		status = git ? 'Creating the service and queueing the first build…' : 'Creating the service and queueing the first deploy…';
		try {
			const out = await runAction<CreateOutput>('services.create', input, undefined);
			const d = out.deploy;
			created.service = out.service.service;
			created.number = d?.deploy;
			created.warnings = out.service.warnings;
			created.port = out.service.public_port;
			created.applied = out.applied;
			created.notice = out.notice;
			status = '';
			await goto(d ? deployPath(out.service.project, out.service.name, d.deploy) : `${servicePath(out.service)}${out.build ? '/builds' : ''}`);
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			if (err.code === 'network') {
				await fail('Could not reach the server. The service may have been created; check Services before trying again.', {});
				return;
			}
			const msg = actionMessage(err.message);
			// A refused variable names itself ("variable "NAME": ..."): it goes back to its row, and the disclosure opens.
			if (err.status === 400 && /variable "/.test(err.message)) {
				const m = mapServerError(err.message, envRows);
				if (m.key !== null) {
					await fail('1 problem. The service was not created.', {}, { rows: { [m.key]: { [m.field === 'name' ? 'name' : 'value']: m.text } }, summary: [{ ...m, text: `${envRows.find((r) => r.key === m.key)?.name || 'Variable'}: ${m.text}` }] });
					return;
				}
			}
			const f = err.status === 400 || err.status === 409 ? fieldOf(err.message) : undefined;
			if (f) {
				// The field shows the server's words once; the summary only says where to look.
				const text = msg.replace(/^[a-z_.]+:\s*/i, '');
				// A project's server is fixed: the refusal says where it is and how a name can be used again.
				await fail('The service was not created. Fix the field below and try again.', { [f]: f === 'project' && err.status === 409 && / is on /.test(text) ? `${text}. ${PROJECT_SERVER_HINT}` : text });
			} else await fail(msg, {});
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>{site ? 'Publish a static site' : git ? 'Deploy from a git repository' : 'Deploy a Docker image'} · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb">
	<ol class="crumbs" role="list">
		<li><a href="/services">Services</a></li>
		<li><span aria-current="page">New service</span></li>
	</ol>
</nav>
<div class="head">
	<div>
		<PageHeading>{site ? 'Publish a static site' : git ? 'Deploy from a git repository' : 'Deploy a Docker image'}</PageHeading>
		<p class="sub">{#if site}ServerDock takes the ready files and serves them itself: no container runs.{:else}{git ? 'ServerDock builds the Dockerfile in the repository, then runs it.' : 'ServerDock pulls the image and runs it.'} Traffic is sent only once it is healthy.{/if}</p>
	</div>
</div>

<NewKinds current={site ? 'static' : git ? 'git' : 'image'} />

<Alerts error={summary} {links} {status} bind:this={alerts} />

<form novalidate onsubmit={submit} oninput={clearError} class="narrow">
	<Card id="c-image" title={git ? 'Repository and name' : 'Image and name'} landmark={false}>
		{#if site}
			<fieldset>
				<legend>Where the files come from</legend>
				<label class="choice"><input type="radio" name="site-from" value="git" bind:group={siteFrom} /> A git repository</label>
				<label class="choice"><input type="radio" name="site-from" value="image" bind:group={siteFrom} /> A Docker image</label>
			</fieldset>
		{/if}
		<div class="formgrid">
			<div>
				<Field id="f-project" label="Project" bind:value={project} list="project-list" error={errors.project} describedby={remotes.length > 0 || existingServer !== undefined ? 'project-server-hint' : undefined} hint="A group of services. A new name makes a new project." />
				<datalist id="project-list">{#each projects as p (p)}<option value={p}></option>{/each}</datalist>
				<EnvironmentPick id="f-environment" projects={refs} bind:project />
			</div>
			<Field id="f-name" label="Name" bind:value={name} autocomplete="off" error={errors.name} hint="Lowercase letters, digits and -, for example web." />
			{#if chooseServer}
				<div class="field full">
					<label for="f-server">Server</label>
					<select id="f-server" bind:value={serverChoice} aria-describedby="f-server-hint{errors.server ? ' f-server-error' : ''}" aria-invalid={errors.server ? 'true' : undefined}>
						<option value="local">This server</option>
						{#each remotes as r (r.name)}<option value={r.name}>{r.name} ({statusMark(r.status).word})</option>{/each}
					</select>
					<p id="f-server-hint" class="hint">Where a new project runs.{serverNote ? ` ${serverNote}` : ''}</p>
					{#if errors.server}<p id="f-server-error" class="error">{errors.server}</p>{/if}
					<p id="project-server-hint" class="hint">{PROJECT_SERVER_HINT}</p>
				</div>
			{:else if existingServer !== undefined && (remotes.length > 0 || existingServer !== 'local')}
				<div class="full">
					<Field id="f-server-fixed" label="Server" value={existingServer === 'local' ? 'This server' : existingServer} readonly error={errors.server} hint="The project already runs here, so its new services do too.{serverNote ? ` ${serverNote}` : ''}" />
					<p id="project-server-hint" class="hint under">{PROJECT_SERVER_HINT}</p>
				</div>
			{/if}
			{#if git}
				<div class="full">
					<Field id="f-repo" label="Repository address" bind:value={repo} autocomplete="off" error={errors.repo} hint="For example https://github.com/owner/repo. For a private one that needs a stored token, create the service first, then choose the token on its Builds tab." />
				</div>
				<Field id="f-branch" label="Branch" bind:value={branch} autocomplete="off" error={errors.branch} hint="A push to it builds and deploys." />
				<p class="hint full">ServerDock reads <code>serverdock.toml</code> from the repository: whoever can push can then change the port, the command and more. You can switch that off under Settings.</p>
				{#if appConnected}<label class="chk"><input type="checkbox" bind:checked={viaApp} /> Use the connected GitHub App</label>{/if}
			{:else}
				<div class="full">
					<Field id="f-image" label="Image" bind:value={image} error={errors.image} hint="For example nginx:1.27. For a private registry, add its sign-in in Settings › Registries first." />
				</div>
			{/if}
			{#if site}
				<div class="full">
					<Field id="f-dir" label="Folder with the files" bind:value={dir} autocomplete="off" error={errors.dir} hint={git ? 'The folder of the repository that holds index.html, such as dist. ServerDock runs no build for it. A folder that starts with / is taken from the image the Dockerfile builds.' : 'The folder of the image that holds index.html, such as /usr/share/nginx/html.'} describedby="f-dir-public" />
					<p id="f-dir-public" class="hint under">Everything with an ordinary name in this folder becomes public: backup files, source maps and config files too.</p>
					<label class="chk"><input type="checkbox" bind:checked={spa} /> Single-page app: an unknown address gets index.html</label>
					{#if onRemote}<p class="hint">A static site runs on this server only: choose a project that is here.</p>{/if}
				</div>
			{/if}
			{#if !site}
			<div>
				<Field
					id="f-container-port"
					label="Port your app listens on (optional)"
					bind:value={containerPort}
					inputmode="numeric"
					error={errors.containerPort}
					describedby={suggestion ? 'port-suggestion' : undefined}
					hint="Empty for a worker with no web traffic."
				/>
				{#if suggestion}
					<p id="port-suggestion" class="hint under">
						Suggested for {suggestion.image}: port {suggestion.port}.
						{#if containerPort.trim() !== String(suggestion.port)}
							<button type="button" onclick={() => usePort(suggestion.port)}>Use port {suggestion.port}</button>
						{/if}
					</p>
				{/if}
			</div>
			{/if}
			{#if onRemote}
				<p class="hint" id="remote-reason" data-testid="remote-hides">Apps on another server are served on their own domains: add one after the service exists. A public port is not available there. Bind mounts are not available there either.</p>
			{:else}
				<Field
					id="f-domain"
					label="Domain (optional)"
					bind:value={domain}
					autocomplete="off"
					error={errors.domain}
					hint="Serve this service on its own name, with an automatic Let's Encrypt certificate. Point the name at this server first."
				/>
			{/if}
		</div>
	</Card>

	<details class="more first" bind:open={envOpen}>
		<summary>Environment variables (optional)</summary>
		<p class="hint">Used by the first deploy. Secrets are hidden after the service is created.</p>
		<EnvEditor
			bind:rows={envRows}
			bind:showTyped={envShowTyped}
			idp="nenv"
			caption="Environment variables of the new service"
			errors={envErrors}
			onedit={() => {}}
			say={(m) => (status = m)}
			onfielderror={(key, field, text) => {
				envErrors = { ...envErrors, [key]: { ...envErrors[key], [field]: text } };
				status = text;
				document.getElementById(envFieldId('nenv', key, field))?.focus();
			}}
			onclearerror={(key, field) => {
				const e = envErrors[key];
				if (!e || !(field in e)) return;
				const { [field]: _gone, ...rest } = e;
				envErrors = { ...envErrors, [key]: rest };
			}}
		/>
	</details>

	<details class="more" bind:open={advancedOpen}>
		<summary>Advanced</summary>
		<p class="hint">{site ? 'A public port, besides the domain.' : 'Public port, health check, deploy strategy and timings. The defaults suit most apps.'}</p>
		{#if !onRemote}
			<div class="port">
				<Field
					id="f-public-port"
					label="Public port (optional)"
					bind:value={publicPort}
					inputmode="numeric"
					error={errors.publicPort}
					describedby={publicPort.trim() ? 'public-sec6' : undefined}
					hint={publicNumber
						? `Exposes the app on the internet at http://${host}:${publicNumber}, unless your host's firewall blocks the port.`
						: "Leave empty to keep the app private. A public port exposes the app on the internet at this server's address, unless your host's firewall blocks the port."}
				/>
				{#if publicPort.trim()}<p id="public-sec6" class="hint sec6">
					<StatusIcon name="warn" />
					{sharesPanelDraft(publicNumber)}
					<a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a>
				</p>{/if}
				{#if publicNumber}<p class="hint">After the deploy the app will be at <code>{appAddress(publicNumber)}</code>.</p>{/if}
			</div>
		{/if}
		{#if !site}
		<fieldset aria-describedby="health-hint">
			<legend>Health check</legend>
			<p class="hint" id="health-hint">How ServerDock decides the new version is ready before it takes traffic.{healthKind === undefined ? " Chosen for you (TCP when you give a port, otherwise stays running) until you pick one." : ""}</p>
			<div class="choices">
				{#each HEALTH as [kind, words] (kind)}
					<label class="choice"><input type="radio" name="health" value={kind} checked={effectiveKind === kind} onchange={() => (healthKind = kind)} /> {words}</label>
				{/each}
			</div>
			{#if effectiveKind === 'http'}
				<Field id="f-health-path" label="Health check path" bind:value={healthPath} error={errors.healthPath} hint="Starts with /, for example /health." />
			{/if}
		</fieldset>

		<fieldset>
			<legend>Strategy</legend>
			<div class="choices">
				<div class="choice">
					<input type="radio" id="st-bg" name="strategy" value="blue_green" aria-describedby="strategy-bg" bind:group={strategy} />
					<label for="st-bg">Blue-green</label>
					<p id="strategy-bg" class="hint">Starts the new version beside the old one and switches when it is healthy. The app stays up.</p>
				</div>
				<div class="choice">
					<input type="radio" id="st-sf" name="strategy" value="stop_first" aria-describedby="strategy-sf" bind:group={strategy} />
					<label for="st-sf">Stop-first</label>
					<p id="strategy-sf" class="hint">Stops the old version, then starts the new one. The app is briefly down, and only one version ever runs. Use it for apps that cannot run twice.</p>
				</div>
			</div>
		</fieldset>
		<div class="formgrid">
			<Field id="f-timeout" label="Health timeout (seconds)" bind:value={timeoutS} inputmode="numeric" error={errors.timeoutS} hint="How long the new version has to become healthy. 5 to 600, default 60." />
			<Field id="f-passes" label="Health passes" bind:value={passes} inputmode="numeric" error={errors.passes} hint="Consecutive passing checks needed. 1 to 10, default 3." />
			<Field id="f-drain" label="Drain time (seconds)" bind:value={drainS} inputmode="numeric" error={errors.drainS} hint="Blue-green: how long the old version keeps finishing requests. 10 to 300, default 10." />
			<Field id="f-grace" label="Stop grace (seconds)" bind:value={graceS} inputmode="numeric" error={errors.graceS} hint="How long a stopping container may take before it is killed. 0 to 300, default 10." />
		</div>
		{/if}
	</details>

	<div class="actions">
		<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Creating the service…' : 'Create and deploy'}</button>
		<a class="button" href="/services">Cancel</a>
	</div>
</form>

<style>
	.full {
		grid-column: 1 / -1;
	}
	.formgrid {
		margin: 0;
	}
	.under {
		margin: -0.5rem 0 1rem;
	}
	.first {
		margin-top: 1rem;
	}
	.port {
		margin-top: 0.75rem;
	}
	.chk {
		align-self: center;
	}
	fieldset {
		margin-top: 0.5rem;
		min-width: 0;
	}
	/* a folder's path has no spaces to wrap at (320 px with 200 % text) */
	.full {
		min-width: 0;
		overflow-wrap: anywhere;
	}
</style>
