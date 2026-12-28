<script lang="ts">
	// PREVIEW (phase 3, C2): what still gets security fixes, and until when.
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import Notice from '../../../../../lib/preview/security/Notice.svelte';
	import { ITEMS, type Item } from '../../../../../lib/preview/security/eos';

	let dialog: Dialog | undefined = $state();
	let open: Item | undefined = $state();
	const how = (i: Item) => {
		open = i;
		dialog?.open();
	};
</script>

<svelte:head><title>End of support · ServerDock</title></svelte:head>

{#if preview.fail}
	<Notice>endoflife.date could not be reached. These dates come from the copy inside ServerDock, made on 12 December 2026.</Notice>
{/if}

<p class="note">Software past its date gets no more security fixes. It keeps working, but new holes stay open.</p>

<Card id="eos" title="System, databases, runtimes and Docker" landmark={false}>
	<ResponsiveTable
		caption="Support of the software in use"
		hideCaption
		cardsWhenTight
		columns={[
			{ key: 'what', label: 'What' },
			{ key: 'version', label: 'Version' },
			{ key: 'used', label: 'Used by' },
			{ key: 'ends', label: 'Security fixes end on' },
			{ key: 'state', label: 'State' },
			{ key: 'act', label: 'Action' }
		]}
		rows={ITEMS}
		rowKey={(i) => `${i.what} ${i.version}`}
		rowLabel={(i) => `${i.what} ${i.version}`}
		empty="Nothing was found."
	>
		{#snippet cell(i, key)}
			{#if key === 'what'}<span><b>{i.what}</b><span class="small">{i.kind}</span></span>
			{:else if key === 'version'}{i.version}
			{:else if key === 'used'}{i.usedBy}
			{:else if key === 'ends'}{i.ends ?? (i.state === 'Supported' ? 'No date announced' : 'Not known')}
			{:else if key === 'state'}
				{#if i.state === 'Supported'}<Badge icon="ok" word="Supported" />
				{:else if i.state === 'Ends soon'}<Badge icon="warn" word={i.soon!} />
				{:else if i.state === 'Ended'}<Badge icon="error" word="Ended" tone="strong" />
				{:else}<Badge symbol="?" word="Unknown" tone="dashed" />{/if}
			{:else if i.state === 'Supported'}<span aria-hidden="true">–</span><span class="sr">Nothing to do</span>
			{:else if i.app}<a class="button" href="/preview/project/service">Open app<span class="sr"> {i.usedBy}</span></a>
			{:else}<button type="button" onclick={() => how(i)}>See how to upgrade<span class="sr"> {i.what} {i.version}</span></button>{/if}
		{/snippet}
	</ResponsiveTable>
</Card>

<Dialog bind:this={dialog} title={open ? `Upgrade ${open.what} ${open.version}` : ''} headingFirst>
	{#if open}
		<p>Used by {open.usedBy}. ServerDock does not upgrade it by itself.</p>
		<ol>{#each open.steps ?? [] as s (s)}<li>{s}</li>{/each}</ol>
		<div class="actions end"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
	{/if}
</Dialog>

<style>
	ol {
		padding-left: 1.25rem;
	}
	.end {
		justify-content: flex-end;
	}
</style>
