<script lang="ts">
	import Badge from '../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import ResponsiveTable from '../../../../../../lib/ResponsiveTable.svelte';
	import UsageCard from '../../../../../../lib/UsageCard.svelte';
	import UpdateCard from '../../../../../../lib/UpdateCard.svelte';
	import { runAction } from '../../../../../../lib/api';
	import { queuedMessage, useService } from '../../../../../../lib/servicectx.svelte';
	import { rollbackSpec } from '../../../../../../lib/rollback';
	import { KIND_WORDS, breakable, canRollBackTo, deployPath, deployResult, stagesSummary, triggeredBy, type DeployItem, type QueuedDeploy } from '../../../../../../lib/services';
	import { absolute } from '../../../../../../lib/time';

	const ctx = useService();
	let dialog: ConfirmDialog | undefined = $state();

	const columns = [
		{ key: 'number', label: 'Deploy' },
		{ key: 'result', label: 'Result' },
		{ key: 'image', label: 'Image' },
		{ key: 'by', label: 'Triggered by' },
		{ key: 'stages', label: 'Stages' },
		{ key: 'when', label: 'When' },
		{ key: 'actions', label: 'Actions' }
	];

	async function rollBack(d: DeployItem) {
		const svc = ctx.service;
		if (!svc || !ctx.idle()) return;
		const ref = ctx.ref;
		// A rollback keeps the settings (and the strategy) the target deploy recorded.
		const strategy = d.strategy || svc.strategy;
		const spec = await rollbackSpec(ref, d, strategy);
		if (ctx.ref !== ref) return;
		const ok = await dialog?.ask(spec);
		if (!ok || ctx.ref !== ref) return;
		const end = ctx.begin('Rollback request sent, waiting for the answer…');
		if (!end) return;
		try {
			const q = await runAction<QueuedDeploy>('services.rollback', { service: ref, to: d.number });
			if (ctx.ref !== ref) return;
			await ctx.load(false);
			ctx.say(queuedMessage(`Rollback to #${d.number}`, q));
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />

<Card id="deploys" title="Deploys" subpage>
	{#if ctx.deploys && ctx.deploys.length === 0}
		<p class="note">No deploys yet. Use Deploy above to run this service for the first time.</p>
	{:else if ctx.deploys}
		{#if ctx.loadError}<p class="note"><span aria-hidden="true">◌</span> Status unknown: this list may be out of date.</p>{/if}
		<p class="note">Times are UTC. A queued or running deploy changes only when you use Refresh; its page shows more.</p>
		<ResponsiveTable
			hideCaption
			caption="Deploys of {ctx.ref}, newest first"
			{columns}
			rows={ctx.deploys}
			rowKey={(r: DeployItem) => r.number}
			rowLabel={(r: DeployItem) => `Deploy #${r.number}`}
			empty="No deploys."
		>
			{#snippet cell(r: DeployItem, key: string)}
				{#if key === 'number'}
					#{r.number}{#if r.kind !== 'deploy'}{' '}<span class="hint">({KIND_WORDS[r.kind] ?? r.kind})</span>{/if}
				{:else if key === 'result'}
					{@const res = deployResult(r)}
					<Badge symbol={res.symbol} word={res.word} tone={r.status === 'failed' ? 'strong' : res.word === 'Unknown' ? 'dashed' : 'normal'} />
					{#if r.status === 'failed' && r.reason}<span class="small">{r.reason}</span>{/if}
				{:else if key === 'image'}
					<code>{#each breakable(r.image_ref || 'unknown') as part, i (i)}{part}<wbr />{/each}</code>
				{:else if key === 'by'}
					{triggeredBy(r)}
				{:else if key === 'stages'}
					{stagesSummary(r)}
				{:else if key === 'when'}
					{absolute(r.created_at)}
				{:else if key === 'actions'}
					<span class="acts">
						<a href={deployPath(ctx.project, ctx.name, r.number)} aria-label="Details of deploy #{r.number}">Details</a>
						{#if canRollBackTo(r)}
							<button type="button" onclick={() => rollBack(r)} aria-disabled={ctx.busy ? 'true' : undefined}>Roll back to #{r.number}</button>
						{/if}
					</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	{:else}
		<p class="note">Loading the deploys…</p>
	{/if}
</Card>

{#key ctx.ref}<UsageCard service={ctx.ref} />{#if ctx.live}<UpdateCard service={ctx.ref} />{/if}{/key}
