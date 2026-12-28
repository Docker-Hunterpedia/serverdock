<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { say, services, shop } from '../../../../../lib/preview/project/state.svelte';

	type Row = { name: string; use: string; by: 'ServerDock' | 'You' | 'Dokploy' | 'Docker'; project: string; members: string[]; range: string; locked?: string };
	const MADE = 'ServerDock keeps it';
	let extra: Row[] = $state([{ name: 'old-test', use: 'Your own network. Nothing uses it.', by: 'You', project: 'None', members: [], range: '10.89.7.0/24' }]);
	const rows: Row[] = $derived([
		{ name: 'serverdock-web', use: 'Website access: the proxy reaches apps with a domain.', by: 'ServerDock', project: 'All', members: ['proxy', ...services().filter((s) => s.domains.length).map((s) => s.name)], range: '10.89.0.0/24', locked: MADE },
		{ name: 'serverdock-shop', use: 'Project network: services find each other by name.', by: 'ServerDock', project: 'shop', members: services().filter((s) => !shop.networks.some((n) => n.members.includes(s.name))).map((s) => s.name), range: '10.89.1.0/24', locked: MADE },
		...shop.networks.map((n, i): Row => ({ name: `shop-${n.name}`, use: `Your network ${n.name}${n.noInternet ? ', without internet' : ''}.`, by: 'You', project: 'shop', members: n.members, range: `10.89.${2 + i}.0/24`, locked: n.members.length ? 'In use: take its services out first' : undefined })),
		{ name: shop.shared.name, use: 'Shared: two projects use one database.', by: 'You', project: 'shop, blog', members: [...shop.shared.members, ...shop.shared.other], range: '10.89.6.0/24', locked: 'In use: take its services out first' },
		...extra,
		{ name: 'dokploy-network', use: 'Dokploy connects its apps and its proxy with it.', by: 'Dokploy', project: 'None', members: ['dokploy', 'dokploy-traefik'], range: '10.0.1.0/24', locked: 'Read only: Dokploy made it' },
		{ name: 'bridge', use: 'Docker’s default for containers started by hand.', by: 'Docker', project: 'None', members: [], range: '172.17.0.0/16', locked: 'Read only: part of Docker' }
	]);

	let dialog: Dialog | undefined = $state();
	let confirm: Dialog | undefined = $state();
	let name = $state('');
	let error = $state('');
	let target = $state('');
	function create(e: SubmitEvent) {
		e.preventDefault();
		const n = name.trim();
		if (!/^[a-z][a-z0-9-]{0,29}$/.test(n)) return void (error = 'Use lower case letters, digits and dashes, starting with a letter.');
		if (rows.some((r) => r.name === n)) return void (error = `There is already a network called ${n}.`);
		extra.push({ name: n, use: 'Your own network. Nothing uses it yet.', by: 'You', project: 'None', members: [], range: `10.89.${8 + extra.length}.0/24` });
		dialog?.close();
		say(`Network ${n} created.`);
	}
	function remove() {
		extra = extra.filter((r) => r.name !== target);
		shop.networks = shop.networks.filter((n) => `shop-${n.name}` !== target);
		confirm?.close();
		say(`Network ${target} removed.`);
	}
</script>

<svelte:head><title>Networks · Docker · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Networks</PageHeading>
		<p class="sub">Every network on this server, what it is for and who made it.</p>
	</div>
	<div class="actions">
		<button type="button" class="primary" onclick={() => { name = error = ''; dialog?.open(); }}><PIcon name="plus" /> Create network</button>
		<a class="button" href="/preview/project/networks">Networks of shop</a>
	</div>
</div>

<Card id="all-nets" title="{rows.length} networks">
	<ResponsiveTable caption="Docker networks" hideCaption cardsWhenTight {rows} rowKey={(r) => r.name} rowLabel={(r) => r.name} empty="No networks."
		columns={[{ key: 'name', label: 'Name' }, { key: 'use', label: 'What it is for' }, { key: 'by', label: 'Made by' }, { key: 'project', label: 'Project' }, { key: 'members', label: 'Members' }, { key: 'range', label: 'Range' }, { key: 'act', label: 'Actions' }]}>
		{#snippet cell(r: Row, key: string)}
			{#if key === 'name'}<code class="nw">{r.name}</code>
			{:else if key === 'use'}<span class="use">{r.use}</span>
			{:else if key === 'by'}{r.by}
			{:else if key === 'project'}{r.project}
			{:else if key === 'members'}<span class="members">{r.members.join(', ') || 'None'}</span>
			{:else if key === 'range'}<code class="nw">{r.range}</code>
			{:else if r.locked}<span class="locked">{r.locked}</span>
			{:else}<button type="button" onclick={() => { target = r.name; confirm?.open(); }}>Remove<span class="sr"> {r.name}</span></button>{/if}
		{/snippet}
	</ResponsiveTable>
</Card>

<Dialog bind:this={dialog} title="Create network">
	<form onsubmit={create} novalidate>
		<Field id="d-name" label="Name" bind:value={name} {error} hint="It starts empty. Add services from a project." />
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">Create network</button></div>
	</form>
</Dialog>
<Dialog bind:this={confirm} title="Remove {target}?" headingFirst>
	<p>Nothing is connected to it, so no service is affected.</p>
	<div class="actions"><button type="button" onclick={() => confirm?.close()}>Cancel</button><button type="button" class="danger-confirm" onclick={remove}>Remove {target}</button></div>
</Dialog>

<style>
	.head .primary {
		gap: 0.375rem;
	}
	.nw {
		white-space: nowrap;
	}
	@media (min-width: 56.25rem) {
		.use {
			display: inline-block;
			min-width: 11rem;
		}
	}
	.members {
		color: var(--muted);
	}
	.locked {
		display: inline-block;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.actions {
		justify-content: flex-end;
	}
	.head .actions {
		justify-content: flex-start;
	}
</style>
