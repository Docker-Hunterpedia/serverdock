<script lang="ts">
	// Databases (plan 0008): the one-click Postgres, MySQL and Redis services, and a form to create one.
	// A database is an ordinary service; its password lives in a secret variable and is never shown here.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../lib/api';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import Field from '../../../lib/Field.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';
	import { DATABASES_DOCS_URL, ENGINES, engineLabel, listDatabases, type CreateDatabaseOutput, type Database } from '../../../lib/databases';
	import { loadErrorMessage } from '../../../lib/services';

	let dbs: Database[] | undefined = $state();
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	let project = $state('');
	let name = $state('');
	let engine: 'postgres' | 'mysql' | 'redis' = $state('postgres');
	let dbName = $state('');
	let deployNow = $state(true);
	let errors: Record<string, string> = $state({});
	let busy = $state(false);

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await listDatabases(c.signal);
			if (c !== ctrl) return;
			dbs = out;
			loadError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to create the database', 'Create'));
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
	});

	const NAME_RULE = 'A lowercase letter first, then lowercase letters, digits and single hyphens (30 at most).';
	const nameOK = (s: string) => /^[a-z][a-z0-9]*(-[a-z0-9]+)*$/.test(s) && s.length <= 30;

	async function create(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		if (!nameOK(project.trim())) errs.project = NAME_RULE;
		if (!nameOK(name.trim())) errs.name = NAME_RULE;
		if (engine !== 'redis' && dbName.trim() !== '' && !/^[a-z][a-z0-9_]{0,30}$/.test(dbName.trim())) errs.dbname = 'A lowercase letter first, then lowercase letters, digits and _ (31 at most).';
		errors = errs;
		if (Object.keys(errs).length) {
			const n = Object.keys(errs).length;
			alert = `${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was created.`;
			links = Object.keys(errs).map((k) => ({ id: `db-${k}`, text: `${k === 'dbname' ? 'Database name' : k === 'project' ? 'Project' : 'Name'}: ${errs[k]}` }));
			await tick();
			alerts?.focus();
			return;
		}
		busy = true;
		alert = null;
		links = [];
		status = 'Creating…';
		try {
			const input: Record<string, unknown> = { project: project.trim(), name: name.trim(), engine, deploy: deployNow };
			if (engine !== 'redis' && dbName.trim()) input.db_name = dbName.trim();
			const out = await withStepUp(() => runAction<CreateDatabaseOutput>('databases.create', input));
			status = `${out.database.service} created. ${out.notice}`;
			name = '';
			dbName = '';
			await load();
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was created.';
				return;
			}
			alert = err instanceof ApiError ? err.message : 'The database could not be created.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Databases · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Databases</PageHeading>
		<p class="sub">PostgreSQL, MySQL and Redis as services, with encrypted backups to S3 · times are UTC</p>
	</div>
</div>

<Alerts error={alert ?? loadError} {links} {status} bind:this={alerts} />

<div class="stack">
	<Card id="dbs" title="Your databases">
		{#if dbs === undefined && !loadError}
			<p>Loading…</p>
		{:else if dbs && dbs.length === 0}
			<p>No databases yet. Create one below; other services of the same project reach it by its name.</p>
			<p><a href={DATABASES_DOCS_URL} target="_blank" rel="noopener noreferrer">Read how databases and backups work (opens GitHub)</a></p>
		{:else if dbs}
			<ResponsiveTable
				caption="Databases"
				hideCaption
				columns={[
					{ key: 'service', label: 'Database' },
					{ key: 'engine', label: 'Engine' },
					{ key: 'host', label: 'Address' },
					{ key: 'backups', label: 'Backups' }
				]}
				rows={dbs}
				rowKey={(d) => d.service}
				rowLabel={(d) => d.service}
				empty="No databases."
			>
				{#snippet cell(d, key)}
					{#if key === 'service'}
						<a href="/databases/{d.service}">{d.service}</a>
					{:else if key === 'engine'}
						{engineLabel(d.engine)}
					{:else if key === 'host'}
						<code>{d.host}:{d.port}</code>
					{:else}
						{d.schedule ? `Scheduled: ${d.schedule} (${d.timezone}), keep ${d.keep}` : 'No schedule'}
					{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}
	</Card>

	<Card id="new-db" title="Create a database">
		<form onsubmit={create} novalidate>
			<Field id="db-project" label="Project" bind:value={project} error={errors.project} hint="The project of the services that use it (a new project is created if needed)." autocomplete="off" />
			<Field id="db-name" label="Name" bind:value={name} error={errors.name} hint="The host name other services connect to, for example db." autocomplete="off" />
			<fieldset class="engines">
				<legend>Engine</legend>
				{#each ENGINES as e (e.id)}
					<label class="chk"><input type="radio" name="engine" value={e.id} bind:group={engine} /> {e.label}</label>
				{/each}
			</fieldset>
			{#if engine !== 'redis'}
				<Field id="db-dbname" label="Database name (optional)" bind:value={dbName} error={errors.dbname} hint="Default app." autocomplete="off" />
			{/if}
			<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Start it now (queue the first deploy)</label>
			<p class="hint">A password is generated and stored as a secret variable. Your next step is a fresh authenticator code, because the database gets a volume.</p>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Creating…' : 'Create database'}</button>
			</div>
		</form>
	</Card>
</div>

<StepUpDialog bind:this={stepUp} />

<style>
	.engines {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		gap: 0 1.25rem;
	}
	.engines legend {
		font-weight: 600;
		padding: 0;
		margin-bottom: 0.25rem;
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
</style>
