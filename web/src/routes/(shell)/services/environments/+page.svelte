<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import Empty from '../../../../lib/Empty.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	// The environments of one project side by side (plan 0039, D): what runs in each, promote to production, compare the
	// names of variables and files, add one, adopt a project, delete one. Loaded on navigation and by Refresh; no polling.
	import { isAdmin, usesServerFolder } from '../../../../lib/me.svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import EnvironmentName from '../../../../lib/EnvironmentName.svelte';
	import Field from '../../../../lib/Field.svelte';
	import FormDialog from '../../../../lib/FormDialog.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import StateBadge from '../../../../lib/StateBadge.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { ApiError, changedSince, runAction, signedOutReason } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import { deletionRecords } from '../../../../lib/dns';
	import { PRODUCTION, adoptable, environmentNameError, isPreview, onlyChannels, type ProjectRef } from '../../../../lib/environments';
	import { promoteFlow, type Promoted } from '../../../../lib/promote';
	import { lastServiceLines } from '../../../../lib/sharedvars';
	import { deployPath, getService, listServices, loadErrorMessage, mutationMessage, servicePath, type Service } from '../../../../lib/services';

	type Schemas = components['schemas'];
	type Info = Schemas['EnvironmentsGetOutput'];
	type Env = NonNullable<Info['environments']>[number];
	type EnvService = NonNullable<Env['services']>[number];
	type Diff = Schemas['EnvironmentsDiffOutput'];
	type SharedSets = Schemas['ProjectsVariablesOutput'];

	const project = $derived(page.url.searchParams.get('project') ?? '');

	let info: Info | undefined = $state();
	let services: Service[] = $state([]);
	let projects: ProjectRef[] = $state([]);
	let gone = $state(false);
	let loadFailed = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	/** Services whose delete this page was told is queued: they stay listed until the job is done. */
	let queued: string[] = $state([]);
	let promoted: { to: string; deploy: number; notice: string } | undefined = $state();
	let adopted: { text: string; notice: string; services: string[] } | undefined = $state();
	let diff: { out: Diff; from: string; to: string } | undefined = $state();

	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let ctrl: AbortController | undefined;
	/** The project the page shows; an answer for another one is dropped. */
	let shown = '';

	onDestroy(() => {
		ctrl?.abort();
		shown = '';
		confirmDialog?.close();
		formDialog?.close();
	});
	$effect(() => {
		const p = project;
		untrack(() => {
			if (p === shown) return;
			shown = p;
			info = undefined;
			gone = false;
			queued = [];
			promoted = adopted = diff = undefined;
			adoptName = adoptEnv = adoptNameError = adoptEnvError = cmpFrom = cmpTo = status = '';
			error = null;
			if (p) void load(false);
		});
	});

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const p = project;
		loadFailed = false;
		if (announce) {
			error = null;
			status = 'Refreshing…';
		}
		try {
			const [i, s, l] = await Promise.all([
				runAction<Info>('environments.get', { project: p }, c.signal),
				listServices(c.signal),
				runAction<{ projects: ProjectRef[] }>('projects.list', {}, c.signal)
			]);
			if (c !== ctrl) return;
			info = i;
			services = s;
			projects = l.projects;
			gone = false;
			if (announce) {
				// A delete that did not run says so on the service: it is not queued any more. An old comparison goes too.
				queued = queued.filter((r) => !s.find((x) => x.service === r)?.needs_attention?.startsWith('delete_'));
				diff = undefined;
				status = 'Updated.';
			}
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof ApiError && e.status === 404) {
				gone = true;
				info = undefined;
				status = announce ? '' : status;
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			info = undefined;
			loadFailed = true;
			await fail(msg);
		}
	}

	async function fail(message: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = message;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function failure(e: unknown, nothing = 'Nothing was changed.') {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await fail(mutationMessage(e));
	}
	function say(message: string) {
		error = null;
		links = [];
		status = message;
	}
	/** What was done, with focus on it: the control that was used may be far below or gone. A reload that failed makes it
	 *  part of the failure, never a plain success. */
	async function report(message: string) {
		if (error) return fail(`${message} The page could not be loaded again: ${error}`);
		say(message);
		await tick();
		alerts?.focusStatus();
	}
	/** One action at a time; null (and said) while another runs. */
	function begin(label: string): (() => void) | null {
		if (busy) {
			say('Another action is running. Try again when it finishes.');
			return null;
		}
		busy = true;
		say(label);
		return () => (busy = false);
	}

	const envs = $derived((info?.environments ?? []).filter((e) => !isPreview(e.environment)));
	const production = $derived(envs.find((e) => e.environment === PRODUCTION));
	const others = $derived(envs.filter((e) => e.environment !== PRODUCTION));
	const byRef = $derived(new Map(services.map((s) => [s.service, s])));
	const rows = $derived([...new Set(envs.flatMap((e) => (e.services ?? []).map((s) => s.name)))].sort());
	const columns = $derived([
		{ key: 'service', label: 'Service' },
		// The prefix keeps a project called "service" apart from the first column.
		...envs.map((e) => ({ key: `p:${e.project}`, label: `${e.environment} (${e.project}${e.server === 'local' ? '' : `, on ${e.server}`})` }))
	]);
	const cellOf = (key: string, name: string) => {
		const env = envs.find((e) => `p:${e.project}` === key)!;
		return { env, svc: (env.services ?? []).find((s) => s.name === name) };
	};

	/** The production service a version in this cell can be promoted to, if any. A database is never promoted. */
	function promoteTarget(env: Env, s: EnvService): string | undefined {
		if (!production || env === production || s.deploy == null || env.server !== production.server) return undefined;
		const to = `${production.project}/${s.name}`;
		if (!(production.services ?? []).some((x) => x.name === s.name)) return undefined;
		return byRef.get(to)?.database || byRef.get(`${env.project}/${s.name}`)?.database ? undefined : to;
	}

	async function promote(env: Env, s: EnvService, to: string) {
		if (!confirmDialog || s.deploy == null) return;
		const p = shown;
		promoted = undefined;
		await promoteFlow({
			dialog: confirmDialog,
			from: `${env.project}/${s.name}`,
			to,
			image: s.image,
			number: s.deploy,
			toProduction: true,
			reread: async () => {
				await load(false);
				const now = envs.find((e) => e.project === env.project)?.services?.find((x) => x.name === s.name);
				return now?.deploy == null ? undefined : { image: now.image, number: now.deploy };
			},
			here: () => shown === p,
			begin,
			done: (r: Promoted) => {
				promoted = { to: r.service, deploy: r.deploy, notice: r.notice ?? '' };
				const queuedText = `Deploy #${r.deploy} of ${r.service} is queued. It is not live yet.`;
				say(queuedText);
				// The button that was pressed can be far below: focus goes to what was said, or to why the page is not up to date.
				const p = shown;
				void load(false)
					.then(tick)
					.then(() => {
						if (shown === p) void report(queuedText);
					});
			},
			cancelled: () => say('Cancelled. Nothing was promoted.'),
			fail: (e) => failure(e, 'Nothing was promoted.')
		});
	}

	// ---- compare (environments.diff): names only, never a value --------------------------
	let sameChosen = $state(false);
	let cmpFrom = $state('');
	let cmpTo = $state('');
	const from = $derived(envs.find((e) => e.project === cmpFrom) ?? others[0] ?? envs[0]);
	const to = $derived(envs.find((e) => e.project === cmpTo) ?? production ?? envs.find((e) => e !== from));
	const differing = $derived(
		(diff?.out.services ?? []).filter((s) => [s.variables_only_in_from, s.variables_only_in_to, s.files_only_in_from, s.files_only_in_to].some((l) => l?.length))
	);
	const sameShape = $derived(!!diff && differing.length === 0 && !diff.out.services_only_in_from?.length && !diff.out.services_only_in_to?.length);

	async function compare(e: SubmitEvent) {
		e.preventDefault();
		if (!from || !to) return;
		sameChosen = from === to;
		if (sameChosen) return fail('Choose two different environments to compare.', [{ id: 'cmp-to', text: 'Go to the second environment' }]);
		const names = { from: from.environment, to: to.environment };
		const end = begin('Comparing…');
		if (!end) return;
		diff = undefined;
		const p = shown;
		try {
			const out = await runAction<Diff>('environments.diff', { from: from.project, to: to.project });
			if (shown !== p) return;
			diff = { out, ...names };
			say(`Compared ${names.from} with ${names.to}. The result is below the Compare button.`);
		} catch (err) {
			if (shown === p) await failure(err);
		} finally {
			end();
		}
	}

	// ---- adopt an existing project (environments.set) ------------------------------------
	let adoptName = $state('');
	let adoptEnv = $state('');
	let adoptNameError = $state('');
	let adoptEnvError = $state('');
	const candidates = $derived(info ? adoptable(projects, info.project) : []);

	async function adopt(e: SubmitEvent) {
		e.preventDefault();
		if (!info || busy) return;
		const of = info.project;
		const name = adoptEnv.trim();
		const target = adoptName;
		adoptNameError = candidates.includes(target) ? '' : 'Choose the project.';
		adoptEnvError = environmentNameError(name);
		if (adoptNameError || adoptEnvError) {
			return fail('Nothing was changed. Fix the problem and try again.', [
				...(adoptNameError ? [{ id: 'adopt-project', text: `Project: ${adoptNameError}` }] : []),
				...(adoptEnvError ? [{ id: 'adopt-env', text: `Name of the environment: ${adoptEnvError}` }] : [])
			]);
		}
		error = null;
		const ok = await confirmDialog?.ask({
			title: `Make ${target} the ${name} environment of ${of}?`,
			lines: [
				`${target} keeps its services, variables, data and domains. Only its place changes.`,
				`Its apps then get SD_ENV=${name}: a scheduled job or one-off command at its next run, an app at its next deploy. Running containers keep the old value until then, so redeploy the apps afterwards.`
			],
			confirm: 'Make it an environment'
		});
		if (!ok || shown === '') return;
		const end = begin('Request sent, waiting for the answer…');
		if (!end) return;
		adopted = undefined;
		const p = shown;
		try {
			const r = await runAction<Schemas['EnvironmentsSetOutput']>('environments.set', { project: target, of, name });
			if (shown !== p) return;
			adopted = { text: `${r.project} is now the ${r.environment} environment of ${r.environment_of}.`, notice: r.notice, services: r.services ?? [] };
			adoptName = adoptEnv = '';
			await load(false);
			await report(adopted.text);
		} catch (err) {
			if (shown === p) await failure(err);
		} finally {
			end();
		}
	}

	// ---- delete (environments.delete) ----------------------------------------------------
	type Channels = Schemas['NotifyListOutput'];
	async function channelLines(name: string): Promise<string[]> {
		try {
			const only = onlyChannels((await runAction<Channels>('notify.list')).channels ?? [], name);
			return only.map((c) => `The alert channel ${c} lists only ${name}: after the delete it gets only the alerts about the server.`);
		} catch (e) {
			if (e instanceof ApiError && e.status === 401) throw e;
			return [`ServerDock could not read the alert channels. A channel that lists only ${name} gets only the alerts about the server after the delete: check Settings › Notifications.`];
		}
	}

	async function remove(env: Env, why?: string) {
		const name = env.project;
		const list = (env.services ?? []).map((s) => s.name);
		const p = shown;
		if (!list.length) return removeEmpty(env);
		const lock = begin('Reading what the delete touches…');
		if (!lock) return;
		let after: string[];
		let dns: Awaited<ReturnType<typeof deletionRecords>>;
		let found: Service[];
		let variables: string[] = [];
		try {
			after = await channelLines(name);
			variables = await runAction<SharedSets>('projects.variables', { project: name }).then((v) => lastServiceLines(v, true)).catch(() => []);
			dns = await deletionRecords(list.map((s) => `${name}/${s}`));
			// Read now, the detached ones too (only services.get lists them): these are what may be deleted.
			found = await Promise.all(list.map((s) => getService(`${name}/${s}`)));
		} catch (e) {
			return void (await failure(e, 'Nothing was deleted.'));
		} finally {
			lock();
		}
		if (shown !== p) return;
		say('');
		const volumes = found.flatMap((svc, i) => {
			const used = (svc.volumes ?? []).filter((v) => v.kind === 'volume').map((v) => ({ name: v.name ?? '', said: `at ${v.target}` }));
			const detached = (svc.detached_volumes ?? []).filter((d) => !used.some((v) => v.name === d.name)).map((d) => ({ name: d.name, said: 'removed from the service earlier' }));
			return [...used, ...detached].map((v) => ({ id: `${list[i]}/${v.name}`, words: `${list[i]}: ${v.name}, ${v.said}` }));
		});
		const r = await formDialog?.ask({
			title: `Delete the ${env.environment} environment?`,
			lines: [
				...(why ? [why] : []),
				`This deletes every service of ${name}: ${list.join(', ')}. Their containers stop, and their deploy history and logs go. Databases are deleted last. This cannot be undone.`,
				`The environment goes with its last service. A service created in ${name} again makes a project that stands alone, with SD_ENV=production.`,
				...dns.lines,
				...variables
			],
			option: dns.option,
			...(volumes.length ? { list: { heading: 'Volumes of these services:', items: volumes.map((v) => v.words) } } : {}),
			check: {
				label: 'Also delete their volumes and data',
				hint: 'Unchecked: the volumes stay on the server with their data.',
				warning: 'The data in the volumes of these services is deleted and cannot be recovered.',
				confirmChecked: `Delete ${name} and its volumes`,
				titleChecked: `Delete the ${env.environment} environment and its data?`
			},
			after,
			label: `Type ${name} to confirm`,
			value: '',
			confirm: `Delete ${name}`,
			match: name,
			invalid: `Type ${name} exactly as shown, then choose the Delete button.`,
			confirmHint: 'The Delete button works once the name above matches exactly.',
			danger: true
		});
		if (shown !== p) return;
		if (!r?.ok) return say('Cancelled. Nothing was deleted.');
		const end = begin('Delete request sent, waiting for the answer…');
		if (!end) return;
		let changed = '';
		try {
			const out = await runAction<Schemas['EnvironmentsDeleteOutput']>('environments.delete', { project: name, services: list, ...(r.checked ? { delete_volumes: true, volumes: volumes.map((v) => v.id) } : {}), ...(r.option ? { keep_dns: true } : {}) }, undefined, name);
			if (shown !== p) return;
			const q = (out.queued ?? []).map((d) => d.service);
			queued = [...queued, ...q];
			await load(false);
			await report(
				q.length
					? `Delete queued for ${q.join(', ')}. It runs in the background: each service leaves this page when its delete is done. Use Refresh to see what is left.`
					: `Nothing more was queued: every service of ${name} is already being deleted or gone. Use Refresh to see what is left.`
			);
		} catch (e) {
			if (shown !== p) return;
			if (e instanceof ApiError && e.status === 404 && e.message.startsWith('no project ')) {
				await load(false);
				await report(`${name} is already deleted.`);
				return;
			}
			// A delete that stopped halfway says what was queued: the list is read again so it shows what is left.
			if (e instanceof ApiError && e.status !== 401) await load(false);
			changed = changedSince(e);
			await failure(e, 'Nothing was deleted.');
		} finally {
			end();
		}
		// Other volumes than the dialog listed: the page was read again, and the new list is asked about.
		const now = changed && shown === p ? info?.environments?.find((x) => x.project === name) : undefined;
		if (now) await remove(now, changed);
	}

	/** An environment with no service: only its name goes. */
	async function removeEmpty(env: Env) {
		const name = env.project;
		const p = shown;
		const ok = await confirmDialog?.ask({ title: `Delete the ${env.environment} environment?`, lines: [`It has no services. The project ${name} goes, with the variables of this environment.`], confirm: `Delete ${name}` });
		if (!ok || shown !== p) return;
		const end = begin('Delete request sent, waiting for the answer…');
		if (!end) return;
		try {
			await runAction('environments.delete', { project: name, services: [] }, undefined, name);
			if (shown !== p) return;
			await load(false);
			await report(`${name} is deleted.`);
		} catch (e) {
			if (shown !== p) return;
			await load(false);
			await failure(e, 'Nothing was deleted.');
		} finally {
			end();
		}
	}

	const canAdd = $derived(!!info && !gone && !loadFailed && !info.production_missing && isAdmin());
	const clonePath = (p: string, extra = '') => `/services/clone?project=${encodeURIComponent(p)}${extra}`;
</script>

<svelte:head>
	<title>Environments{info ? ` of ${info.project}` : ''} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

<nav aria-label="Breadcrumb">
	<ol class="crumbs onbar" role="list">
		<li><a href="/projects">Projects</a></li>
		<li><span aria-current="page">Environments</span></li>
	</ol>
</nav>
<div class="head">
	<div>
		<PageHeading>Environments of {info?.project ?? (project || 'a project')}</PageHeading>
		<p class="sub">An environment is a separate copy of this project, such as staging, for trying a version before production.</p>
	</div>
	{#if project}<div class="actions">{#if canAdd && info}<a class="button primary" href={clonePath(info.project, '&as=environment')}>Add an environment…</a>{/if}<RefreshButton onclick={() => !busy && load(true)} busy={busy} /></div>{/if}
</div>

<Alerts {error} {links} {status} bind:this={alerts} />

{#if !project}
	<Empty icon="overview"><p>Choose the project first: open Services and use “Environments” under it.</p><p><a class="button" href="/services">Go to Services</a></p></Empty>
{:else if gone}
	<Empty><p>There is no project called <code>{project}</code>. It may have been deleted.</p><p><a class="button" href="/services">Back to Services</a></p></Empty>
{:else if loadFailed}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the environments. Use Refresh to try again.</p>
{:else if !info}
	<p class="note">Loading the environments…</p>
{:else}
	{#if info.production_missing}
		<div class="banner" data-testid="production-missing">
			<p><StatusIcon name="warn" /> The project {info.project} was deleted: {#if others.length}{others.map((e) => e.environment).join(', ')} {others.length === 1 ? 'is' : 'are'} left.{:else}only <a href="/services/previews?project={encodeURIComponent(info.project)}">previews of its pull requests</a> are left.{/if} No version can be promoted and no environment added until {info.project} exists again. {isAdmin() ? 'Either way below makes it production again:' : ''}</p>
			{#if !isAdmin()}<p>Making it production again needs an administrator.</p>{/if}
			{#if isAdmin()}<p class="acts">
				<a href="/services/new">Create a service in the project {info.project}</a>
				{#if others[0]}<a href={clonePath(others[0].project, `&to=${encodeURIComponent(info.project)}`)}>Copy {others[0].project} to the name {info.project}</a>{/if}
			</p>{/if}
		</div>
	{/if}

	{#if promoted}
		{const [pp, pn] = $derived(promoted.to.split('/'))}
		<p class="banner" data-testid="promoted"><a href={deployPath(pp, pn, promoted.deploy)}>Follow deploy #{promoted.deploy} of {promoted.to}</a>{#if promoted.notice}. {promoted.notice}{/if}</p>
	{/if}
	{#if adopted}
		<div class="banner" data-testid="adopted">
			<p>{adopted.text} {adopted.notice}</p>
			{#if adopted.services.length}
				<p>Open each app to redeploy it:</p>
				<ul>
					{#each adopted.services as ref (ref)}
						{const [ap, an] = $derived(ref.split('/'))}
						<li><a href={servicePath({ project: ap, name: an })}>{ref}</a></li>
					{/each}
				</ul>
			{/if}
		</div>
	{/if}

	{#if others.length}
		<ul class="names" role="list" aria-label="Environments" data-testid="env-names">
			{#each envs as e (e.project)}
				<li><EnvironmentName name={e.environment} /><span class="small wrap">{e.project}</span></li>
			{/each}
		</ul>
	{/if}

	<Card id="compare-table" title="What runs where" testid="envs">
		<div class="envtable">
		<ResponsiveTable caption="Services by environment" hideCaption cardsWhenTight {columns} {rows} rowKey={(r: string) => r} rowLabel={(r: string) => r} empty="These projects have no services.">
			{#snippet phone(service: string)}
				<Line>
					{#snippet name()}{service}{/snippet}
					{#snippet note()}
						{#each columns.slice(1) as col (col.key)}
							{const c = $derived(cellOf(col.key, service))}
							{const ref = $derived(`${c.env.project}/${service}`)}
							{const to = $derived(c.svc ? promoteTarget(c.env, c.svc) : undefined)}
							<div class="env">
								<p>
									<b>{col.label}</b> ·
									{#if !c.svc}<span class="muted">not in it</span>
									{:else}<a href={servicePath({ project: c.env.project, name: service })}><span class="sr">{ref}: </span>{c.svc.deploy == null ? 'Not live' : `Deploy #${c.svc.deploy}`}</a> <StateBadge state={c.svc.state} />{/if}
								</p>
								{#if c.svc}
									<p class="muted"><code>{c.svc.image}</code>{#if c.svc.commit}{' '}commit <code>{c.svc.commit.slice(0, 7)}</code>{/if}{#if byRef.get(ref)?.database}{' '}· database: not promoted{/if}</p>
									{#if queued.includes(ref)}<p><strong>Delete queued</strong></p>
									{:else if byRef.get(ref)?.needs_attention === 'delete_confirm_again' || byRef.get(ref)?.needs_attention === 'delete_interrupted'}<p><StatusIcon name="warn" /> A delete did not finish. Delete again.</p>{/if}
									{#if to && !queued.includes(ref) && !isAdmin() && usesServerFolder(byRef.get(to))}<p>Promoting to production needs an administrator: that app uses a folder of the server.</p>
									{:else if to && !queued.includes(ref)}<button type="button" class="line-button" onclick={() => c.svc && promote(c.env, c.svc, to)} aria-disabled={busy ? 'true' : undefined}>Promote to production…<span class="sr">{' '}{ref}</span></button>{/if}
								{/if}
							</div>
						{/each}
					{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(name: string, key: string)}
				{#if key === 'service'}
					<span class="wrap">{name}</span>
				{:else}
					{const c = $derived(cellOf(key, name))}
					{#if !c.svc}
						<span class="muted">Not in {c.env.environment}</span>
					{:else}
						{const ref = $derived(`${c.env.project}/${name}`)}
						{const row = $derived(byRef.get(ref))}
						{const to = $derived(promoteTarget(c.env, c.svc))}
						<span class="line"><a href={servicePath({ project: c.env.project, name })}><span class="sr">{ref}: </span>{c.svc.deploy == null ? 'Not live' : `Deploy #${c.svc.deploy}`}</a> <StateBadge state={c.svc.state} /></span>
						<span class="small wrap"><code>{c.svc.image}</code>{#if c.svc.commit}{' '}commit <code>{c.svc.commit.slice(0, 7)}</code>{/if}</span>
						{#if row?.database}<span class="small">Database: not promoted</span>{/if}
						{#if queued.includes(ref)}<span class="small"><strong>Delete queued</strong></span>
						{:else if row?.needs_attention === 'delete_confirm_again' || row?.needs_attention === 'delete_interrupted'}<span class="small"><StatusIcon name="warn" /> A delete did not finish. Delete again.</span>{/if}
						{#if to && !queued.includes(ref) && !isAdmin() && usesServerFolder(byRef.get(to))}<span class="small">Promoting to production needs an administrator: that app uses a folder of the server.</span>
						{:else if to && !queued.includes(ref)}<button type="button" class="promote" onclick={() => c.svc && promote(c.env, c.svc, to)} aria-disabled={busy ? 'true' : undefined}>Promote to production…<span class="sr">{' '}{ref}</span></button>{/if}
					{/if}
				{/if}
			{/snippet}
		</ResponsiveTable>
		</div>
		{#if production}
			{#each others.filter((e) => e.server !== production.server) as e (e.project)}
				<p class="hint">{e.environment} runs on {e.server === 'local' ? 'this server' : e.server} and production on {production.server === 'local' ? 'this server' : production.server}: a version can be promoted on one server only.</p>
			{/each}
		{/if}
		{#if others.length === 0 && production}<p class="hint">{info.project} has only production. {isAdmin() ? 'Add an environment to compare versions here and promote one to production.' : ''}</p>{/if}
	</Card>

	{#if envs.length > 1}
		<Card id="compare" title="Compare variables and files">
			<p class="note">Which names of variables, paths of config files and services only one of two environments has. Values are never compared or shown.</p>
			<form novalidate onsubmit={compare} class="inrow">
				<div class="field">
					<label for="cmp-from">Compare</label>
					<select id="cmp-from" value={from?.project} onchange={(e) => ((cmpFrom = e.currentTarget.value), (diff = undefined), (sameChosen = false))}>
						{#each envs as e (e.project)}<option value={e.project}>{e.environment} ({e.project})</option>{/each}
					</select>
				</div>
				<div class="field">
					<label for="cmp-to">with</label>
					<select id="cmp-to" value={to?.project} onchange={(e) => ((cmpTo = e.currentTarget.value), (diff = undefined), (sameChosen = false))} aria-invalid={sameChosen ? 'true' : undefined} aria-describedby={sameChosen ? 'cmp-to-error' : undefined}>
						{#each envs as e (e.project)}<option value={e.project}>{e.environment} ({e.project})</option>{/each}
					</select>
					{#if sameChosen}<p id="cmp-to-error" class="error">Choose another environment than the first one.</p>{/if}
				</div>
				<div class="go"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Compare</button></div>
			</form>
			{#if diff}
				<div class="diff" data-testid="diff">
					{#if sameShape}<p>{diff.from} and {diff.to} have the same services, variable names and config file paths.</p>{/if}
					{#if diff.out.services_only_in_from?.length}<p>Services only in {diff.from}: {diff.out.services_only_in_from.join(', ')}</p>{/if}
					{#if diff.out.services_only_in_to?.length}<p>Services only in {diff.to}: {diff.out.services_only_in_to.join(', ')}</p>{/if}
					{#each differing as s (s.name)}
						<h3>{s.name}</h3>
						<ul>
							{#if s.variables_only_in_from?.length}<li>Variables only in {diff.from}: <code>{s.variables_only_in_from.join(', ')}</code></li>{/if}
							{#if s.variables_only_in_to?.length}<li>Variables only in {diff.to}: <code>{s.variables_only_in_to.join(', ')}</code></li>{/if}
							{#if s.files_only_in_from?.length}<li>Config files only in {diff.from}: <code>{s.files_only_in_from.join(', ')}</code></li>{/if}
							{#if s.files_only_in_to?.length}<li>Config files only in {diff.to}: <code>{s.files_only_in_to.join(', ')}</code></li>{/if}
						</ul>
					{/each}
				</div>
			{/if}
		</Card>
	{/if}

	{#if !isAdmin()}
		<p class="note after">Adding, adopting, cloning and deleting environments needs an administrator.</p>
	{:else}
	{#if !info.production_missing}
		<Card id="adopt" title="Use an existing project as an environment">
			{#if candidates.length === 0}
				<p class="note">There is no other project that can be one: it has to stand alone and have no environments of its own.</p>
			{:else}
				<p class="note">For example a copy you cloned earlier. Nothing in it is copied, stopped or deleted.</p>
				<form novalidate onsubmit={adopt} class="inrow">
					<div class="field">
						<label for="adopt-project">Project</label>
						<select id="adopt-project" bind:value={adoptName} aria-invalid={adoptNameError ? 'true' : undefined} aria-describedby={adoptNameError ? 'adopt-project-error' : undefined}>
							<option value="">Choose a project</option>
							{#each candidates as c (c)}<option value={c}>{c}</option>{/each}
						</select>
						{#if adoptNameError}<p id="adopt-project-error" class="error">{adoptNameError}</p>{/if}
					</div>
					<Field id="adopt-env" label="Name of the environment" bind:value={adoptEnv} autocomplete="off" maxlength={20} error={adoptEnvError} hint="For example staging." />
					<div class="go"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Use as environment…</button></div>
				</form>
			{/if}
		</Card>
	{/if}

	{#if envs.length}
		<Card id="separate" title="Clone as a separate project">
			<div class="textrow">
			<p class="note">An independent copy that is not an environment: nothing can be compared or promoted to production from this page.</p>
			<a class="button" href={clonePath(production?.project ?? others[0]?.project ?? project)}>Clone {production?.project ?? others[0]?.project} as a separate project…</a>
			</div>
		</Card>
	{/if}

	{#if others.length}
		<Card id="delete" title="Delete an environment">
			<p class="note">Production is not deleted here: delete its services one by one.</p>
			<ul class="envlist" role="list">
				{#each others as e (e.project)}
					<li>
						<span class="wrap"><strong>{e.environment}</strong>: {e.project}, {(e.services ?? []).length} {(e.services ?? []).length === 1 ? 'service' : 'services'}</span>
						<button type="button" class="danger-confirm" onclick={() => remove(e)} aria-disabled={busy ? 'true' : undefined}>Delete this environment…<span class="sr">{' '}{e.environment}, {e.project}</span></button>
					</li>
				{/each}
			</ul>
		</Card>
	{/if}
	{/if}
{/if}

<style>
	.names {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr));
		gap: 1.125rem;
		list-style: none;
		margin: 0 0 1.125rem;
		padding: 0;
	}
	.names li {
		min-width: 0;
		padding: 0.875rem min(1.25rem, 6.25vw);
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.names .small {
		display: block;
	}
	/* A name has at most 30 characters and no place to break: it may break anywhere at 320 px. */
	.head > div {
		min-width: 0;
	}
	.head :global(h1),
	a.button,
	.banner .acts a {
		overflow-wrap: anywhere;
	}
	/* In the card layout each environment's name sits above its cell: beside it, a narrow phone leaves the version and the
	   promote button a sliver. */
	.envtable :global(.cards dl div) {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.25rem;
		padding: 0.5rem 0;
		border-top: 1px solid var(--line);
	}
	.envtable :global(.cards dt) {
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	/* The fields of a short form and its button on one line; under each other on a phone. An error or a hint under a field
	   does not move the button. */
	.inrow {
		display: grid;
		gap: 1rem;
		margin-top: 1rem;
	}
	.inrow :global(.field) {
		margin: 0;
		min-width: 0;
	}
	.envtable ~ .hint {
		margin: 0.875rem 0 0;
	}
	.after {
		margin-top: 1.125rem;
	}
	@media (min-width: 56.25rem) {
		.inrow {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
			align-items: start;
		}
		.go {
			padding-top: 1.5625rem; /* the label's line and the space under it */
		}
	}
	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.375rem;
	}
	.wrap {
		overflow-wrap: anywhere;
	}
	.muted {
		color: var(--muted);
	}
	.promote {
		margin-top: 0.375rem;
	}
	.diff h3 {
		margin: 0.75rem 0 0.25rem;
		font-size: 1rem;
	}
	.diff :first-child {
		margin-top: 1rem;
	}
	.envlist {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.envlist li {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		align-items: center;
		gap: 0.5rem 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.envlist li:last-child {
		border-bottom: 0;
	}
	.env + .env {
		margin-top: 0.75rem;
	}
	.env p {
		margin: 0;
	}
</style>
