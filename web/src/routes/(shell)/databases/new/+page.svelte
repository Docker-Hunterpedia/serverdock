<script lang="ts">
	// Databases (plan 0008): the one-click Postgres, MySQL and Redis services, and a form to create one.
	// A database is an ordinary service; its password lives in a secret variable and is never shown here.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp, type ActionInput } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import NewKinds from '../../../../lib/NewKinds.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ENGINES, type CreateDatabaseOutput } from '../../../../lib/databases';
	import { dbCreated } from '../../../../lib/flow.svelte';

	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();

	let project = $state('');
	let name = $state('');
	let engine: 'postgres' | 'mysql' | 'redis' = $state('postgres');
	let dbName = $state('');
	let deployNow = $state(true);
	let errors: Record<string, string> = $state({});
	let busy = $state(false);
	let status = $state('');

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to create the database', 'Create'));
		void tick().then(() => document.querySelector<HTMLElement>('h1')?.focus());
	});
	onDestroy(() => setStepUpHandler(undefined));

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
			const input: ActionInput<'databases.create'> = { project: project.trim(), name: name.trim(), engine, deploy: deployNow };
			if (engine !== 'redis' && dbName.trim()) input.db_name = dbName.trim();
			const out = await withStepUp(() => runAction<CreateDatabaseOutput>('databases.create', input));
			dbCreated.service = out.database.service;
			dbCreated.notice = out.notice;
			await goto(`/databases/${out.database.service}`);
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

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/databases">Databases</a></li><li aria-current="page">New database</li></ol></nav>

<div class="head">
	<div>
		<PageHeading>New database</PageHeading>
		<p class="sub">PostgreSQL, MySQL or Redis as a service of a project</p>
	</div>
</div>

<NewKinds current="database" />

<Alerts error={alert} {links} {status} bind:this={alerts} />

<div class="stack narrow">
	<Card id="new-db" title="Details">
		<form onsubmit={create} novalidate>
			<fieldset class="engines">
				<legend>Engine</legend>
				{#each ENGINES as e (e.id)}
					<label class="chk eng"><input type="radio" name="engine" value={e.id} bind:group={engine} /> {e.label}</label>
				{/each}
			</fieldset>
			<div class="formgrid">
			<Field id="db-project" label="Project" bind:value={project} error={errors.project} hint="The project of the services that use it." autocomplete="off" />
			<Field id="db-name" label="Name" bind:value={name} error={errors.name} hint="The host name other services connect to, for example db." autocomplete="off" />
			</div>
			{#if engine !== 'redis'}
				<Field id="db-dbname" label="Database name (optional)" bind:value={dbName} error={errors.dbname} hint="Default app." autocomplete="off" />
			{/if}
			<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Start it now (queue the first deploy)</label>
			<p class="hint">A password is generated and stored as a secret variable. Your next step is a fresh authenticator code, because the database gets a volume.</p>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Creating…' : 'Create database'}</button>
				<a class="button" href="/databases">Cancel</a>
			</div>
		</form>
	</Card>
</div>

<StepUpDialog bind:this={stepUp} />

<style>
	.formgrid {
		margin: 0;
	}
	.engines {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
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
	.eng {
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		padding: 0 0.875rem;
		background: var(--surface);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
</style>
