<script lang="ts">
	// Databases (plan 0008): the database services, and a button to create one (/databases/new).
	// A database is an ordinary service; its password lives in a secret variable and is never shown here.
	import { isAdmin } from '../../../lib/me.svelte';
	import { onDestroy, onMount } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import { DATABASES_DOCS_URL, engineLabel, listDatabases, scheduleWords, type Database } from '../../../lib/databases';
	import { loadErrorMessage } from '../../../lib/services';

	let dbs: Database[] | undefined = $state();
	let loadError: string | null = $state(null);
	let ctrl: AbortController | undefined;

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
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());
</script>

<svelte:head>
	<title>Databases · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">Projects</p>
		<PageHeading>Databases</PageHeading>
		<p class="sub">Databases as services, with encrypted backups · times are UTC</p>
	</div>
	{#if isAdmin()}<div class="actions"><a class="primary" href="/databases/new">New database</a></div>{/if}
</div>

<Alerts error={loadError} />

<div class="stack">
	<Card id="dbs" title="Your databases">
		{#if dbs === undefined && !loadError}
			<p>Loading…</p>
		{:else if dbs && dbs.length === 0}
			<p>No databases yet. {isAdmin() ? 'Create one with New database' : 'An administrator can create one'}; other services of the same project reach it by its name.</p>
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
						{#if d.problem}<p class="small problem"><StatusIcon name="error" /> {d.problem}</p>{/if}
					{:else if key === 'host'}
						<code>{d.host}:{d.port}</code>
					{:else}
						{d.schedule ? `${scheduleWords(d.schedule)} (${d.timezone}), keep ${d.keep}` : 'No schedule'}
					{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}
	</Card>
</div>

