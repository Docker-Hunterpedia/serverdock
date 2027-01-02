<script lang="ts">
	import Line from '../../../lib/Line.svelte';
	import Empty from '../../../lib/Empty.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	// Change requests (plan 0038): what an AI client asked for over MCP. Nothing here has happened yet: a person reads what
	// would run and approves or rejects it. The client's own words are shown as a quote and never in a title, button or dialog.
	import { plain } from '../../../lib/labels';
	import { onDestroy, onMount, tick } from 'svelte';
	import { runAction, actionCall, type ActionInput } from '../../../lib/api';
	import type { components } from '../../../lib/api-types';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import FormDialog from '../../../lib/FormDialog.svelte';
	import ConfirmDialog from '../../../lib/ConfirmDialog.svelte';
	import Mark from '../../../lib/Mark.svelte';
	import type { Mark as MarkInfo } from '../../../lib/mark';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import { MCP_DOCS_URL, loadErrorMessage } from '../../../lib/services';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import { absolute } from '../../../lib/time';

	type Request = components['schemas']['ChangesListOutput']['requests'][number];
	type Decision = components['schemas']['ChangesApproveOutput'];

	let requests: Request[] | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let form: FormDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	const open = $derived((requests ?? []).filter((r) => r.plan));
	const settled = $derived((requests ?? []).filter((r) => !r.plan));
	const MARKS: Record<string, MarkInfo> = {
		running: { symbol: '…', word: 'Being carried out' },
		done: { symbol: '●', word: 'Approved' },
		failed: { icon: 'error', word: 'Approved, did not work' },
		rejected: { symbol: '◌', word: 'Rejected' },
		expired: { symbol: '◌', word: 'Expired' }
	};
	/** The settled ones carry no plan any more, only the action's name. */
	const WORDS: Record<string, string> = {
		'backups.run': 'Back up now',
		'builds.cancel': 'Cancel a build',
		'builds.start': 'Build and deploy',
		'cron.run': 'Run a job',
		'cron.stop': 'Stop a job',
		'deploys.cancel': 'Cancel a deploy',
		'services.delete': 'Delete',
		'services.deploy': 'Deploy',
		'services.redeploy': 'Redeploy',
		'services.restart': 'Restart',
		'services.rollback': 'Roll back',
		'services.set_maintenance': 'Change maintenance mode',
		'services.set_resources': 'Change the limits'
	};
	const mark = (r: Request): MarkInfo => MARKS[r.state] ?? { symbol: '◌', word: r.state };

	async function load(announce = false) {
		if (announce) status = ''; // so that the same words are read out again
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<{ requests: Request[] }>('changes.list', {}, c.signal);
			if (c !== ctrl) return;
			requests = out.requests;
			error = null;
			if (announce) status = `Updated. ${open.length} waiting.`;
		} catch (e) {
			if (c !== ctrl) return;
			error = (await loadErrorMessage(e)) ?? null;
		}
	}
	onMount(() => {
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
	});

	// Such a client can have been steered by what a stranger wrote into a log (plan 0047).
	const READS_LOGS = 'This client reads logs, which strangers can write to';
	/** Two requests can ask for the same thing: the number tells them apart. */
	const named = (r: Request) => `Request ${r.id}: ${r.plan?.title}`;
	const line = (l: NonNullable<Request['plan']>['lines'][number]) => l.quoted ? `${l.label}: changed too, to the text quoted on the page` : `${l.label}: ${l.now && l.then ? `${l.now} → ${l.then}` : (l.then ?? l.now)}`;

	async function decide<N extends 'changes.approve' | 'changes.reject'>(name: N, input: ActionInput<N>, said: (d: Decision) => string) {
		busy = true;
		error = null;
		status = 'Sending your decision…';
		let failed: string | null = null;
		let done = '';
		try {
			const d = await runAction<Decision>(...actionCall(name, input));
			if (d.state === 'failed') failed = `Approved, but it did not work: ${d.result}`;
			else done = said(d);
		} catch (e) {
			failed = (await loadErrorMessage(e)) ?? null;
		}
		await load(); // also after a refusal: it may say that something changed
		busy = false;
		status = done;
		error = failed ?? error;
		await tick();
		if (error) alerts?.focus();
		else alerts?.focusStatus();
	}
	async function approve(r: Request) {
		if (busy || !r.plan) return;
		const title = r.plan.title;
		const of = r.owner ? ` of ${r.owner}, ${r.owner_role === 'member' ? 'a member' : 'an administrator'}` : '';
		const lines = [`Asked by API token “${plain(r.token)}”${of}, ${absolute(r.created_at)}.`, ...(r.reads_logs ? [`${READS_LOGS}.`] : []), ...r.plan.lines.map(line), 'It runs at once, as you.'];
		const ok = r.confirm
			? (await form?.ask({
					title: `${named(r)}?`,
					lines: [...lines, 'This cannot be undone.'],
					label: `Type ${r.confirm} to confirm`,
					value: '',
					match: r.confirm,
					invalid: `Type ${r.confirm} exactly as shown.`,
					confirm: 'Approve and run',
					danger: true
				}))?.ok
			: await confirm?.ask({ title: `${named(r)}?`, lines, confirm: 'Approve and run' });
		if (ok) await decide('changes.approve', { id: r.id, digest: r.digest ?? '', ...(r.confirm ? { confirm: r.confirm } : {}) }, (d) => `${title}: ${d.result}.`);
	}
	async function reject(r: Request) {
		if (!busy) await decide('changes.reject', { id: r.id }, () => `${r.plan?.title}: rejected. Nothing was changed.`);
	}
</script>

<svelte:head><title>Change requests · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Change requests</PageHeading>
	</div>
	<div class="actions"><RefreshButton onclick={() => load(true)} /></div>
</div>
<p class="hint">An AI client can ask for a change here if its token may. Nothing happens before you approve it. <a href={MCP_DOCS_URL} target="_blank" rel="noopener noreferrer">How it works (opens the website)</a></p>
<Alerts {error} {status} bind:this={alerts} />

{#if requests}
	{#each open as r (r.id)}
		<Card id="request-{r.id}" title={named(r)} landmark={false} testid="request">
			{#if r.reads_logs}<p><StatusIcon name="warn" /> <strong>{READS_LOGS}</strong></p>{/if}
			<dl class="kv wide">
				{#each r.plan!.lines as l, i (i)}
					<dt>{l.label}</dt>
					<dd>{l.now}{#if l.now && l.then}{' '}<span aria-hidden="true">→</span><span class="sr">becomes</span>{' '}{/if}{#if l.quoted}<q>{l.then}</q><br /><span class="hint">Text from an AI client, not checked.</span>{:else if l.then}<strong>{l.then}</strong>{/if}</dd>
				{/each}
				{#if r.plan!.state}<dt>State now</dt><dd>{r.plan!.state}</dd>{/if}
				<dt>Asked by</dt>
				<dd>API token “{plain(r.token)}”{#if r.owner}{' '}of {r.owner}, {r.owner_role === 'member' ? 'a member' : 'an administrator'}{/if}, {absolute(r.created_at)}. Expires {absolute(r.expires_at)}.</dd>
				<dt>Its reason</dt>
				<dd><q>{r.reason}</q><br /><span class="hint">Text from an AI client, not checked.</span></dd>
			</dl>
			<details>
				<summary>Exactly what would run</summary>
				<p><code>{r.action}</code> <code>{r.input}</code></p>
			</details>
			{#if r.risk === 'destructive'}<p><StatusIcon name="warn" /> This removes something for good.</p>{/if}
			{#if r.blocked}<p><StatusIcon name="warn" /> It can't be approved: {r.blocked}.</p>{/if}
			<div class="actions">
				{#if !r.blocked}<button type="button" class={r.confirm ? 'danger-confirm' : 'primary'} aria-disabled={busy} onclick={() => approve(r)}>Approve…<span class="sr"> {named(r)}</span></button>{/if}
				<button type="button" aria-disabled={busy} onclick={() => reject(r)}>Reject<span class="sr"> {named(r)}</span></button>
			</div>
		</Card>
	{:else}
		<Empty icon="archive"><p>Nothing is waiting for you.</p></Empty>
	{/each}

	{#if settled.length > 0}
		<Card id="decided" title="Decided">
			<ResponsiveTable
				caption="Decided change requests"
				hideCaption
				columns={[
					{ key: 'what', label: 'Request' },
					{ key: 'by', label: 'Asked by', phone: 'row' },
					{ key: 'when', label: 'When', phone: 'row' },
					{ key: 'state', label: 'Result', phone: 'state' }
				]}
				rows={settled}
				rowKey={(r) => r.id}
				rowLabel={(r) => r.target}
				empty=""
			>
				{#snippet phone(r)}
					<Line facts={[WORDS[r.action] ?? r.action, `asked by ${plain(r.token)}${r.owner ? ` of ${r.owner} (${r.owner_role})` : ''}`, absolute(r.decided_at ?? r.created_at)]}>
						{#snippet name()}<a href="/services/{r.target.split(/[ #]/)[0]}">{r.target}</a>{/snippet}
						{#snippet badge()}<span><Mark symbol={mark(r).symbol} icon={mark(r).icon} /> {mark(r).word}</span>{/snippet}
						{#snippet note()}{#if r.result}{r.result} {/if}{#if r.reads_logs}{READS_LOGS}{/if}{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(r, key)}
					{#if key === 'what'}{WORDS[r.action] ?? r.action}: <a href="/services/{r.target.split(/[ #]/)[0]}">{r.target}</a>
					{:else if key === 'by'}{plain(r.token)}{#if r.owner}<span class="small">{' '}of {r.owner} ({r.owner_role})</span>{/if}{#if r.reads_logs}<span class="small">. {READS_LOGS}</span>{/if}
					{:else if key === 'when'}{absolute(r.decided_at ?? r.created_at)}
					{:else}<Mark symbol={mark(r).symbol} icon={mark(r).icon} /> {mark(r).word}{r.result ? `: ${r.result}` : ''}
					{/if}
				{/snippet}
			</ResponsiveTable>
		</Card>
	{/if}
{:else if !error}
	<p>Loading…</p>
{/if}

<ConfirmDialog bind:this={confirm} />
<FormDialog bind:this={form} />

<style>
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
	}
	summary {
		min-height: var(--target);
		padding-block: 0.625rem;
		cursor: pointer;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
