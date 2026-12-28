<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StateWord from '../../../../../lib/preview/project/StateWord.svelte';
	import { say, shop, type State } from '../../../../../lib/preview/project/state.svelte';

	type Row = { pr: number; branch: string; app: string; url: string; state: State; updated: string };
	const rows: Row[] = [
		{ pr: 42, branch: 'checkout-fix', app: 'web', url: 'pr-42.shop.example.com', state: 'running', updated: '2 h ago' },
		{ pr: 39, branch: 'new-search', app: 'web', url: 'pr-39.shop.example.com', state: 'stopped', updated: '3 days ago' }
	];
</script>

<svelte:head><title>Previews · {shop.name} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Previews</PageHeading>
		<p class="sub">A copy of an app for each open pull request. This tab works as it does today.</p>
	</div>
	<div class="actions">
		<button type="button" onclick={() => say('Preview settings stay as they are today.')}>Preview settings</button>
	</div>
</div>

<Card id="open-previews" title="Open previews">
	<ResponsiveTable caption="Open previews" hideCaption rows={rows} rowKey={(r) => r.pr} rowLabel={(r) => `Pull request ${r.pr}`} empty="No open previews."
		columns={[{ key: 'pr', label: 'Pull request' }, { key: 'app', label: 'App' }, { key: 'url', label: 'Address' }, { key: 'state', label: 'State' }, { key: 'updated', label: 'Updated' }]}>
		{#snippet cell(r: Row, key: string)}
			{#if key === 'pr'}#{r.pr} {r.branch}{:else if key === 'url'}<code>{r.url}</code>{:else if key === 'state'}<StateWord state={r.state} />{:else if key === 'app'}{r.app}{:else}{r.updated}{/if}
		{/snippet}
	</ResponsiveTable>
</Card>
