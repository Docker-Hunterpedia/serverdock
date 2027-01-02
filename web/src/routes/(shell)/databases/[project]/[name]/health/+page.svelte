<script lang="ts">
	import Line from '../../../../../../lib/Line.svelte';
	import ActionRow from '../../../../../../lib/ActionRow.svelte';
	// Database › Health (plan 0064 A): one reading when the page is opened and when asked again. Nothing is read
	// otherwise, and nothing is stored: there is no history. Query texts are asked for by a button of their own and
	// stay only while the page is open.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../../../../lib/api';
	import Card from '../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import GuideLink from '../../../../../../lib/GuideLink.svelte';
	import NeedsAdmin from '../../../../../../lib/NeedsAdmin.svelte';
	import DatabaseHead from '../../../../../../lib/DatabaseHead.svelte';
	import RefreshButton from '../../../../../../lib/RefreshButton.svelte';
	import ResponsiveTable from '../../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../../../lib/StepUpDialog.svelte';
	import { figures, lasted, took, type Health, type SlowQuery } from '../../../../../../lib/dbhealth';
	import { isAdmin } from '../../../../../../lib/me.svelte';
	import { loadErrorMessage } from '../../../../../../lib/services';
	import { docUrl } from '../../../../../../lib/site';

	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	let view: Health | undefined = $state();
	/** Why the last reading failed: then no old number is shown. */
	let unread = $state('');
	let problem = $state('');
	/** Said to screen readers only: what the page itself already shows. */
	let status = $state('');
	/** How the last change ended, shown to everybody. */
	let said = $state('');
	let busy = $state(false);
	/** What is being changed: the database restarts, so nothing else is asked meanwhile. */
	let changing = $state('');
	let readAt = $state('');
	let confirm: ConfirmDialog | undefined = $state();
	let slowCard: HTMLElement | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let ctrl: AbortController | undefined;
	// Turning slow queries on or off asks for a fresh code.
	// "Turning on" is not said while the code is asked for.
	onMount(() =>
		setStepUpHandler(async () => {
			const was = changing;
			changing = '';
			const ok = await stepUp!.ask(`This changes how ${ref} starts, and restarts it.`, 'Confirm');
			if (ok) changing = was;
			return ok;
		})
	);
	onDestroy(() => {
		setStepUpHandler(undefined);
		ctrl?.abort();
	});
	$effect(() => {
		void ref;
		untrack(() => {
			view = undefined;
			unread = problem = changing = said = '';
			if (isAdmin()) void read(false);
		});
	});

	const say = (text: string) => {
		status = '';
		void tick().then(() => (status = text));
	};
	/** A result of a change: visible, and announced by being a status line. */
	const tell = (text: string) => {
		said = '';
		void tick().then(() => (said = text));
	};

	/** One reading; texts: with the texts of the slow queries. A newer one ends the older. */
	async function read(texts: boolean, announce = '') {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const hid = !texts && !!view?.texts;
		busy = true;
		problem = '';
		try {
			const out = await runAction<Health>(texts ? 'databases.health_texts' : 'databases.health', { service: ref }, c.signal);
			if (c !== ctrl) return;
			view = out;
			unread = '';
			readAt = `${new Date().toISOString().slice(11, 19)} UTC`;
			const hidden = hid && announce !== 'Query texts are hidden.' ? ' Query texts are hidden again.' : '';
			if (announce || hidden) say((announce + hidden).trim());
		} catch (e) {
			if (c !== ctrl || c.signal.aborted) return;
			const message = e instanceof ApiError ? await loadErrorMessage(e) : 'It could not be read.';
			if (message === undefined || c !== ctrl) return; // signed out
			view = undefined;
			unread = message;
			say(unread);
			await tick();
			if (document.activeElement === document.body) document.querySelector<HTMLElement>('[data-testid="unread"]')?.focus();
		} finally {
			if (c === ctrl) busy = false;
		}
	}

	/** The button that was pressed may be gone: the focus goes to the card's heading. */
	async function refocus() {
		await tick();
		if (document.activeElement !== document.body) return;
		const title = slowCard?.querySelector<HTMLElement>('h2');
		title?.setAttribute('tabindex', '-1');
		title?.focus();
	}

	async function turn(on: boolean) {
		if (busy || changing) return;
		const at = ref;
		const down = 'the database is deployed again, and its apps lose their connection for some seconds.';
		const noWait = 'It is refused while the service has saved changes that are not deployed, or other work of this database is under way.';
		const ok = await confirm!.ask(
			on
				? {
						title: `Turn on slow queries for ${at}?`,
						lines: [
							`Usually ${down}`,
							'Postgres records query times only with the module pg_stat_statements, which is loaded when it starts. It uses about 2 MB of the database’s memory.',
							'If it does not start with it, the setting is taken back and it is started as before.',
							noWait
						],
						confirm: 'Turn on'
					}
				: {
						title: `Turn off slow queries for ${at}?`,
						lines: [`If the database runs with the module, ${down}`, 'The recorded times are no longer shown.', noWait],
						confirm: 'Turn off'
					}
		);
		if (!ok || at !== ref) return;
		changing = `Turning ${on ? 'on' : 'off'} slow queries. The database may restart, which can take a few minutes. Leaving this page does not stop it.`;
		problem = said = '';
		say(changing);
		try {
			const out = await withStepUp(() => runAction<{ note: string }>('databases.slow_queries_set', { service: at, on }));
			if (at !== ref) return; // another database's page by now
			changing = '';
			await read(false);
			tell(out.note);
		} catch (e) {
			if (at !== ref) return;
			changing = '';
			if (e instanceof Cancelled) return tell('Cancelled. Nothing was changed.');
			const message =
				// A proxy's own error page (502, 504, 524) says nothing about what the server did, and on HTTP/2 has no words.
				e instanceof ApiError && e.code !== 'network' && e.code !== 'error' && e.message
					? e.message
					: 'The answer was lost. It may still be working: read again, and look at the database’s deploys.';
			await read(false);
			problem = message;
		} finally {
			await refocus();
		}
	}

	async function reset() {
		if (busy || changing) return;
		const ok = await confirm!.ask({ title: `Start the numbers of ${ref} again from zero?`, lines: ['The recorded slow queries are cleared. Your data is not changed.'], confirm: 'Start again from zero' });
		if (!ok) return;
		try {
			await runAction('databases.health_reset', { service: ref });
		} catch (e) {
			problem = e instanceof ApiError ? e.message : 'The numbers could not be cleared.';
			return say(problem);
		}
		await read(false);
		tell('The numbers start again from zero.');
		await refocus();
	}

	const redis = $derived(view?.engine === 'redis');
	const rows = $derived(view?.reading?.slow ?? []);
	const number = (q: SlowQuery) => rows.indexOf(q) + 1;
</script>

<svelte:head>
	<title>Health · {ref} · ServerDock</title>
</svelte:head>

{#if !isAdmin()}
	<NeedsAdmin />
{:else}
<DatabaseHead tab="health">
	{#snippet actions()}
		<GuideLink href={docUrl('guides/database-health/')} about="database health" />
		<RefreshButton label="Read again" busy={!!changing} onclick={() => !busy && !changing && void read(false, 'Read again.')} />
	{/snippet}
</DatabaseHead>
<p class="sub">
	{#if busy}Reading…{:else if readAt && view?.reading}Read at {readAt}.{:else if unread}Not read.{/if}
	Nothing is read while this page is closed, so there is no history here.
</p>

<p class="sr" role="status">{status}</p>

	{#if problem}<p class="banner" role="alert"><StatusIcon name="error" /> {problem}</p>{/if}
	{#if changing}<p class="unknown-note" data-testid="changing"><StatusIcon name="info" /> {changing}</p>{/if}
	<p class={said ? 'said' : 'sr'} role="status" data-testid="said">{#if said}<StatusIcon name="info" />{/if} {said}</p>

	{#if unread}
		<p class="unknown-note" data-testid="unread" tabindex="-1"><StatusIcon name="error" /> <b>{unread}</b> Its health is unknown. This does not always mean that it is down: look at its service, then read again.</p>
	{:else if view?.unread}
		<p class="unknown-note" data-testid="unread" tabindex="-1"><StatusIcon name="info" /> <b>{view.unread}</b></p>
		{#if view.slow.can_turn_off || view.slow.why}
			<div class="stack" bind:this={slowCard}>
				<Card id="slow" title="Slow queries" landmark={false}>
					{#if view.slow.why}<p>{view.slow.why}</p>{/if}
					{#if view.slow.can_turn_off}
						<p>ServerDock turned on the module for this database. Turning it off does not need the database to answer.</p>
						<button type="button" aria-disabled={!!changing} onclick={() => turn(false)}>Turn off slow queries…</button>
					{/if}
				</Card>
			</div>
		{/if}
	{:else if view?.unavailable}
		<p class="unknown-note">{view.unavailable}</p>
	{:else if view?.reading}
		<dl class="strip">
			{#each figures(view.engine, view.reading) as f (f.label)}
				<div>
					<dt>{f.label}</dt>
					<dd>
						<span class="fig">{f.value}</span>
						{#if f.meter}<meter min="0" max={f.meter.max} value={f.meter.value} aria-label="{f.label}: {f.value}"></meter>{/if}
						{#if f.sub}<span class="small">{f.sub}</span>{/if}
					</dd>
				</div>
			{/each}
		</dl>

		<Card id="found" title="What we found" landmark={false}>
			{#if view.findings.length}
				<ul class="found" role="list">
					{#each view.findings as f (f.text)}
						<li><StatusIcon name="warn" /><span><b>Worth a look:</b> {f.text}<span class="try"><b>Try:</b> {f.try}</span></span></li>
					{/each}
				</ul>
			{:else}
				<p>Nothing stands out in this reading.</p>
			{/if}
		</Card>

		{#if view.reading.running.length}
			<Card id="running" title="Running now" landmark={false}>
				<p class="note">The kind of each query and how long it has run. Its text is not read.</p>
				<ul class="plain" role="list">
					{#each view.reading.running as q, i (i)}<li><code>{q.kind}</code> for {lasted(q.seconds)}</li>{/each}
				</ul>
			</Card>
		{/if}

		<div class="stack" bind:this={slowCard}>
			<Card id="slow" title={redis ? 'Slow log' : 'Slow queries'} landmark={false}>
				{#snippet actions()}{#if view?.slow?.state === 'on' && !redis}<button type="button" aria-pressed={view.texts} aria-disabled={!!changing} onclick={() => !busy && !changing && void read(!view?.texts, view?.texts ? 'Query texts are hidden.' : 'Query texts are shown.')}>Show query texts</button>{/if}{/snippet}
				{#if view.slow.state === 'on'}
					{#if view.reading.slow_unread}<p class="unknown-note"><StatusIcon name="error" /> Slow queries could not be read this time. Read again to try once more.</p>{/if}
					{#if redis}
						<p class="note">The last commands that Redis found slow. Only the command’s name is read, never its arguments.</p>
					{:else}
						<p class="note">
							{#if view.texts}Strings and numbers are replaced by ? as far as ServerDock can tell; names stay. Look before you share a text: it can still hold personal data.
							{:else}Query text can hold personal data, so it is hidden. Showing it is recorded in the audit log.{/if}
						</p>
					{/if}
					{#if !view.reading.slow_unread}
					<ResponsiveTable
						caption={redis ? 'Slow log' : 'Slow queries'}
						hideCaption
						cardsWhenTight
						columns={redis
							? [
									{ key: 'q', label: 'Command' },
									{ key: 'at', label: 'When', phone: 'row' },
									{ key: 'worst', label: 'Took', phone: 'row' }
								]
							: [
									{ key: 'q', label: 'Query' },
									{ key: 'calls', label: 'Times run', phone: 'row' },
									{ key: 'mean', label: 'Average', phone: 'row' },
									{ key: 'worst', label: 'Slowest', phone: 'row' },
									...(view.texts ? [{ key: 'text', label: 'Text', phone: 'row' }] : [])
								]}
						{rows}
						rowKey={(q) => q.id}
						rowLabel={(q) => q.command ?? `Query ${number(q)}`}
						empty={redis ? 'No slow command is in the log.' : 'No query is recorded yet.'}
					>
						{#snippet phone(q)}
							<Line facts={redis ? [new Date((q.at ?? 0) * 1000).toLocaleString('en-GB'), `took ${took(q.max_ms)}`] : [`run ${q.calls} times`, `average ${took(q.mean_ms ?? 0)}`, `slowest ${took(q.max_ms)}`, !view?.texts && 'text hidden']}>
								{#snippet name()}{#if redis}<code>{q.command}</code>{:else}Query {number(q)}{/if}{/snippet}
								{#snippet note()}{#if !redis && view?.texts}{#if q.text !== undefined}<code>{q.text}</code>{:else}Text not shown: ServerDock cannot tell what in it is a value{/if}{/if}{/snippet}
							</Line>
						{/snippet}
						{#snippet cell(q, key)}
							{#if key === 'q'}
								{#if redis}<code>{q.command}</code>
								{:else if view?.texts}Query {number(q)}
								{:else}<span class="hidden">Query {number(q)} (text hidden)</span>{/if}
							{:else if key === 'text'}
								{#if q.text !== undefined}<code class="text">{q.text}</code>
								{:else}<span class="hidden">Not shown: ServerDock cannot tell what in it is a value</span>{/if}
							{:else if key === 'at'}{new Date((q.at ?? 0) * 1000).toLocaleString('en-GB')}
							{:else if key === 'calls'}{q.calls}
							{:else if key === 'mean'}{took(q.mean_ms ?? 0)}
							{:else}{took(q.max_ms)}{/if}
						{/snippet}
					</ResponsiveTable>
					{/if}
					{#if view.slow.can_reset}
						<ActionRow name="Start from zero">
							Forgets what was recorded so far and records again.
							{#snippet action()}<button type="button" aria-disabled={!!changing} onclick={reset}>Start again from zero…</button>{/snippet}
						</ActionRow>
					{/if}
					{#if view.slow.can_turn_off}
						<ActionRow name="Stop recording">
							Turns the module off for this database.
							{#snippet action()}<button type="button" aria-disabled={!!changing} onclick={() => turn(false)}>Turn off slow queries…</button>{/snippet}
						</ActionRow>
					{/if}
				{:else}
					<p>
						{view.slow.why ??
							(view.slow.state === 'off' && view.engine === 'postgres'
								? 'Off. Postgres does not record query times until the module pg_stat_statements is loaded and set up.'
								: 'Slow queries are not available.')}
					</p>
					<div class="actions">
						{#if view.slow.can_turn_on}<button type="button" class="primary" aria-disabled={!!changing} onclick={() => turn(true)}>Turn on slow queries…</button>{/if}
						{#if view.slow.can_turn_off}<button type="button" aria-disabled={!!changing} onclick={() => turn(false)}>Turn off slow queries…</button>{/if}
					</div>
				{/if}
			</Card>
		</div>
	{/if}
{/if}

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />

<style>
	.sub {
		margin-bottom: 0.75rem;
	}
	.found,
	.plain {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.found li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr);
		gap: 0.625rem;
		padding: 0.5rem 0;
	}
	.try {
		display: block;
		color: var(--muted);
	}
	.stack {
		margin-top: 1.125rem;
	}
	button[aria-disabled='true'] {
		opacity: 0.6;
		cursor: default;
	}
	.actions {
		flex-wrap: wrap;
		margin-block-end: 0.875rem;
	}
	.hidden {
		color: var(--muted);
	}
	.text {
		overflow-wrap: anywhere;
		white-space: pre-wrap;
	}
	meter {
		width: 100%;
	}
</style>
