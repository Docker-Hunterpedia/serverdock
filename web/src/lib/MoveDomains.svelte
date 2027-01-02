<script lang="ts">
	import Line from './Line.svelte';
	// The domains of a move's plan (plan 0046 A): each goes with the app, and what that takes.
	// The certificate and record words are the server's.
	import { startWord, type MoveDomain } from './moves';
	import ResponsiveTable from './ResponsiveTable.svelte';

	/** away: `from` cannot be asked, so it cannot be given the maintenance page either. */
	let { domains, from, to, away = false }: { domains: MoveDomain[]; from: string; to: string; away?: boolean } = $props();

	const columns = [
		{ key: 'name', label: 'Domain' },
		{ key: 'certificate', label: 'Certificate', phone: 'row' },
		{ key: 'record', label: 'DNS record', phone: 'row' }
	];
	const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
</script>

<h3>Domains</h3>
{#if domains.length}
	<p>These go with the app to {to}.</p>
	<div class="domains">
	<ResponsiveTable hideCaption cardsWhenTight caption="Domains that go with the app" {columns} rows={domains} empty="The app has no domain." rowKey={(d: MoveDomain) => d.name} rowLabel={(d: MoveDomain) => d.name}>
		{#snippet phone(d: MoveDomain)}
			<Line facts={[capital(d.record), d.certificate === 'none' ? `no certificate on ${to}, so this is blocked` : capital(d.certificate)]}>
				{#snippet name()}<code>{d.name}</code>{/snippet}
				{#snippet note()}{#if d.certificate === 'none'}What blocks it, above, says what to do.{/if}{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(d: MoveDomain, key: string)}
			{#if key === 'name'}<code>{d.name}</code>
			{:else if key === 'record'}{capital(d.record)}
			{:else if d.certificate === 'none'}None on {to}, so this is blocked. What blocks it, above, says what to do.
			{:else}{capital(d.certificate)}{/if}
		{/snippet}
	</ResponsiveTable>
	</div>
	{#if away}
		<p>{startWord(from)} cannot be told now: visitors whose DNS still leads there may still reach the app on it. Change the records at once.</p>
	{:else}
		<p>Until DNS has changed, visitors whose DNS still leads to {from} get the maintenance page there, not the app. For a record that you made yourself that lasts 48 hours at most, so change it soon after the switch.</p>
	{/if}
{:else}
	<p>The app has no domain.</p>
{/if}

<style>
	/* On a phone the value beside its label is too narrow for these sentences. */
	.domains :global(.cards dl div) {
		flex-direction: column;
	}
	.domains :global(.cards dl dt),
	.domains :global(.cards dl dd) {
		flex: none;
	}
</style>
