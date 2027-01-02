<script lang="ts">
	// The head and the tab row of a database, the same on Overview, Data and Health: name, engine and state.
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import Icon from './Icon.svelte';
	import PageHeading from './PageHeading.svelte';
	import StateBadge from './StateBadge.svelte';
	import { engineLabel, listDatabases, type Database } from './databases';
	import { isAdmin } from './me.svelte';
	import { listServices } from './services';

	let { tab, db, state: known, extra, actions }: { tab: '' | 'data' | 'health'; db?: Database; state?: string; extra?: Snippet; actions?: Snippet } = $props();

	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	const base = $derived(`/databases/${ref}`);
	let read: { ref: string; db?: Database; state?: string } | undefined = $state();

	// Overview has read both already and hands them over; Data and Health have them read here, once.
	$effect(() => {
		const at = ref;
		if (!tab) return;
		void Promise.all([listDatabases().catch(() => []), listServices().catch(() => [])]).then(([dbs, services]) => {
			if (at === ref) read = { ref: at, db: dbs.find((d) => d.service === at), state: services.find((s) => s.service === at)?.state };
		});
	});
	const own = $derived(read?.ref === ref ? read : undefined);
	const shown = $derived(db ?? own?.db);
	const current = $derived(known ?? own?.state);
	const here = $derived(isAdmin() && !!shown && !shown.on_another_server);
	const tabs = $derived(
		[
			{ seg: '', label: 'Overview', icon: 'overview' as const, show: true },
			{ seg: 'data', label: 'Data', icon: 'databases' as const, show: tab === 'data' || (here && ['postgres', 'mysql', 'redis'].includes(shown!.engine)) },
			{ seg: 'health', label: 'Health', icon: 'chart' as const, show: tab === 'health' || here }
		].filter((t) => t.show)
	);
</script>

<div class="head">
	<div>
		<PageHeading>{ref} {#if current}<StateBadge state={current} />{/if}</PageHeading>
		<div class="subline">
			{#if shown}<p class="sub">{engineLabel(shown.engine)} · <a href="/services/{ref}">service page</a> · times are UTC</p>{/if}
			{@render extra?.()}
		</div>
	</div>
	{#if actions}<div class="actions">{@render actions()}</div>{/if}
</div>

<nav aria-label="Database pages" class="tabstrip">
	<ul role="list">
		{#each tabs as t (t.seg)}
			<li><a href={t.seg ? `${base}/${t.seg}` : base} aria-current={tab === t.seg ? 'page' : undefined}><Icon name={t.icon} />{t.label}</a></li>
		{/each}
	</ul>
</nav>
