<script lang="ts">
	import Line from '../../../../../../../lib/Line.svelte';
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import KeptVersions from '../../../../../../../lib/KeptVersions.svelte';
	import PromoteCard from '../../../../../../../lib/PromoteCard.svelte';
	import { runAction } from '../../../../../../../lib/api';
	import { FOLDER_REASON, isAdmin, me, usesServerFolder } from '../../../../../../../lib/me.svelte';
	import { queuedMessage, useService } from '../../../../../../../lib/servicectx.svelte';
	import { rollbackSpec } from '../../../../../../../lib/rollback';
	import { KIND_WORDS, canRollBackTo, deployPath, deployResult, imageParts, isKept, neverLiveBefore, stagesSummary, triggeredBy, type DeployItem, type QueuedDeploy } from '../../../../../../../lib/services';
	import { absolute } from '../../../../../../../lib/time';

	const ctx = useService();
	// Five columns, so the table fits a laptop-width content area without scrolling sideways: the stages summary is
	// the Result cell's second line (a failure's stopped-at stage is its detail), and who started the deploy is the
	// When cell's second line. Where even that does not fit (just above the 900 px switch), the rows show as cards
	// (cardsWhenTight), so the actions are never cut off.
	let dialog: ConfirmDialog | undefined = $state();

	const folder = $derived(!isAdmin() && usesServerFolder(ctx.service));
	// Only an administrator rolls a locked service back (plan 0074).
	const lockedOut = $derived(!isAdmin() && !!ctx.service?.lock);
	const columns = [
		{ key: 'number', label: 'Deploy' },
		{ key: 'result', label: 'Result', phone: 'state' },
		{ key: 'image', label: 'Image', phone: 'detail' },
		{ key: 'when', label: 'When', phone: 'row' },
		{ key: 'actions', label: 'Actions', phone: 'actions' }
	];

	async function rollBack(d: DeployItem) {
		const svc = ctx.service;
		if (!svc || !ctx.idle()) return;
		const ref = ctx.ref;
		// A rollback keeps the settings (and the strategy) the target deploy recorded.
		const strategy = d.strategy || svc.strategy;
		const spec = await rollbackSpec(ref, d, strategy, svc);
		if (ctx.ref !== ref) return;
		const ok = await dialog?.ask(spec);
		if (!ok || ctx.ref !== ref) return;
		const end = ctx.begin('Rollback request sent, waiting for the answer…');
		if (!end) return;
		try {
			const q = await runAction<QueuedDeploy>('services.rollback', { service: ref, to: d.number });
			if (ctx.ref !== ref) return;
			await ctx.load(false);
			if (ctx.ref !== ref) return;
			ctx.say([queuedMessage(`Rollback to #${d.number}`, q), q.warning].filter(Boolean).join(' '));
			ctx.follow({ deploy: q.deploy });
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
		<p class="note">Newest first, times in UTC. {ctx.followStopped ? 'Use Refresh to follow a running deploy, or open its Details.' : 'The list follows a queued or running deploy; open its Details for each step.'}</p>
		{#if folder}<p class="note">{FOLDER_REASON}</p>{/if}
		<ResponsiveTable
			hideCaption
			cardsWhenTight
			caption="Deploys of {ctx.ref}, newest first"
			{columns}
			rows={ctx.deploys}
			rowKey={(r: DeployItem) => r.number}
			rowLabel={(r: DeployItem) => `Deploy #${r.number}`}
			empty="No deploys."
		>
			{#snippet phone(r: DeployItem)}
				{const res = $derived(deployResult(r, neverLiveBefore(ctx.deploys ?? [], r.number)))}
				{const back = $derived(canRollBackTo(r) && !ctx.noStart)}
				<Line
					about=""
					menu={back && !(folder || lockedOut) ? [{ label: `Roll back to #${r.number}`, disabled: ctx.busy, onpick: () => rollBack(r) }] : []}
					facts={[r.kind !== 'deploy' && (KIND_WORDS[r.kind] ?? r.kind), absolute(r.created_at), `by ${triggeredBy(r, me.username)}`, stagesSummary(r)]}
				>
					{#snippet name()}<a href={deployPath(ctx.project, ctx.name, r.number)}>Deploy #{r.number}</a>{/snippet}
					{#snippet badge()}<Badge symbol={res.symbol} icon={res.icon} word={res.word} tone={r.status === 'failed' ? 'strong' : res.word === 'Unknown' ? 'dashed' : 'normal'} />{/snippet}
					{#snippet note()}
						<code>{r.image_ref || 'unknown'}</code>{#if r.image_removed}{' '}· image deleted{/if}
						{#if r.status === 'failed' && r.reason}<p>{r.reason}</p>{/if}
						{#if (folder || lockedOut) && back}<p>Roll back needs an administrator</p>{:else if !back && r.was_live && !r.active && r.rollback === 'unavailable'}<p>Image deleted: can't roll back</p>{/if}
					{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(r: DeployItem, key: string)}
				{#if key === 'number'}
					#{r.number}{#if r.kind !== 'deploy'}{' '}<span class="small dkind">{KIND_WORDS[r.kind] ?? r.kind}</span>{/if}
				{:else if key === 'result'}
					{const res = $derived(deployResult(r, neverLiveBefore(ctx.deploys ?? [], r.number)))}
					<Badge symbol={res.symbol} icon={res.icon} word={res.word} tone={r.status === 'failed' ? 'strong' : res.word === 'Unknown' ? 'dashed' : 'normal'} />
					<span class="small">{stagesSummary(r)}</span>
					{#if r.status === 'failed' && r.reason}<span class="small">{r.reason}</span>{/if}
				{:else if key === 'image'}
					<code class="ref">{#each imageParts(r.image_ref || 'unknown') as part, i (i)}{part}<wbr />{/each}</code>
					{#if r.image_removed}<span class="small">image deleted</span>{/if}
				{:else if key === 'when'}
					{const [day, time] = $derived(absolute(r.created_at).split(/ (.*)/))}
					<span class="nw">{day}</span>{#if time}{' '}<span class="nw">{time}</span>{/if}
					<span class="small">by {triggeredBy(r, me.username)}</span>
				{:else if key === 'actions'}
					<span class="acts row-acts">
						<a href={deployPath(ctx.project, ctx.name, r.number)} aria-label="Details of deploy #{r.number}">Details</a>
						{#if (folder || lockedOut) && canRollBackTo(r) && !ctx.noStart}
							<span class="gone">Needs an administrator<span class="sr"> to roll back to #{r.number}</span></span>
						{:else if canRollBackTo(r) && !ctx.noStart}
							<button type="button" onclick={() => rollBack(r)} aria-disabled={ctx.busy ? 'true' : undefined}>Roll back<span class="sr"> to #{r.number}</span></button>
						{:else if r.was_live && !r.active && r.rollback === 'unavailable'}
							<span class="gone">Image deleted: can't roll back</span>
						{/if}
					</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	{:else}
		<p class="note">Loading the deploys…</p>
	{/if}
</Card>

{#key ctx.ref}
	{#if !ctx.noStart}<PromoteCard />{/if}
	{#if !isKept(ctx.service)}<KeptVersions />{/if}
{/key}

<style>
	.nw {
		white-space: nowrap;
	}
	/* Each action keeps its words on one line. Details and Roll back sit side by side where the column has room and
	   stack where it does not; the table swaps for the cards before anything would be cut off. */
	.row-acts > * {
		white-space: nowrap;
	}
	/* The words that replace Roll back may wrap: a phone card is narrower than they are. */
	.row-acts > .gone {
		white-space: normal;
	}
	/* The kind (Redeploy, Rollback) is a quiet second line under the number, not bold text widening the column. */
	.dkind {
		font-weight: 400;
	}
	/* A slightly smaller image reference in the table, so its longest part (the registry host) fits a narrow column. */
	:global(td) > .ref {
		font-size: 0.8125rem;
	}
</style>
