<script lang="ts">
	// The catalog that comes with ServerDock (plan 0044, E), and the projects installed from it. Nothing is fetched from
	// anywhere else.
	import { onMount } from 'svelte';
	import { ApiError, runAction } from '../../../lib/api';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import { takeListNotice } from '../../../lib/flow.svelte';
	import { ACCOUNT_WORDS, entries, type Catalog } from '../../../lib/templates';

	let catalog: Catalog | undefined = $state();
	let alert: string | null = $state(null);
	let status = $state('');
	const templates = $derived(entries(catalog));
	const nameOf = (id: string) => templates.find((t) => t.id === id)?.name ?? id;
	const versionOf = (id: string) => templates.find((t) => t.id === id)?.version;

	onMount(() => {
		status = takeListNotice().message;
		runAction<Catalog>('templates.list').then(
			(c) => (catalog = c),
			(err) => (alert = err instanceof ApiError ? err.message : 'The templates could not be read.')
		);
	});
</script>

<svelte:head>
	<title>Templates · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Templates</PageHeading>
		<p class="sub">Apps that ServerDock installs from its own catalog, with images that were tested</p>
	</div>
</div>

<Alerts error={alert} {status} />

<div class="stack narrow">
	{#if catalog?.installed.length}
		<Card id="installed" title="Installed">
			<ul class="rows" role="list">
				{#each catalog.installed as i (i.project)}
					<li><div>
						<strong><a href="/templates/installed/{i.project}">{i.project}</a></strong>: {nameOf(i.template)}
						{#if i.account === 'unclaimed'}<span>, first account not claimed yet</span>{/if}
						{#if versionOf(i.template) === undefined}<span>, no more updates come</span>{:else if Number(versionOf(i.template)) > Number(i.version)}<span>, update available</span>{/if}
					</div></li>
				{/each}
			</ul>
		</Card>
	{/if}
	<Card id="catalog" title="Catalog">
		{#if !catalog && !alert}<p>Loading…</p>{/if}
		<ul class="rows" role="list">
			{#each templates as t (t.id)}
				<li><div>
					<strong><a href="/templates/{t.id}">{t.name}</a></strong>: {t.summary}.{#if t.needs.https}{' '}Needs a domain.{/if}
					<span class="hint">{t.licence}. {ACCOUNT_WORDS[t.first_account.kind]}</span>
				</div></li>
			{/each}
		</ul>
	</Card>
</div>

<style>
	/* The shared rows keep a first column for an icon: these have none. */
	.rows li > div {
		grid-column: 1 / -1;
	}
</style>
