<script lang="ts">
	// The domains of a move's plan (plan 0046 A): each goes with the app, and what that takes.
	// The certificate and record words are the server's.
	import type { MoveDomain } from './moves';
	import ResponsiveTable from './ResponsiveTable.svelte';

	let { domains, from, to }: { domains: MoveDomain[]; from: string; to: string } = $props();

	const columns = [
		{ key: 'name', label: 'Domain' },
		{ key: 'certificate', label: 'Certificate' },
		{ key: 'record', label: 'DNS record' }
	];
	const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
</script>

<h3>Domains</h3>
{#if domains.length}
	<p>These go with the app to {to}.</p>
	<ResponsiveTable hideCaption cardsWhenTight caption="Domains that go with the app" {columns} rows={domains} empty="The app has no domain." rowKey={(d: MoveDomain) => d.name} rowLabel={(d: MoveDomain) => d.name}>
		{#snippet cell(d: MoveDomain, key: string)}
			{#if key === 'name'}<code>{d.name}</code>
			{:else if key === 'record'}{capital(d.record)}
			{:else if d.certificate === 'none'}None on {to}, so the move is blocked. Switch this domain to an automatic certificate, or remove it, then show the plan again.
			{:else}{capital(d.certificate)}{/if}
		{/snippet}
	</ResponsiveTable>
	<p>Until DNS has changed, visitors whose DNS still leads to {from} get the maintenance page there, not the app. For a record that you made yourself that lasts 48 hours at most, so change it soon after the switch.</p>
{:else}
	<p>The app has no domain.</p>
{/if}
