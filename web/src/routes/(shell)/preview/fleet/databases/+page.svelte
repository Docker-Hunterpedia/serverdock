<script lang="ts">
	// PREVIEW (phase 3, D5): values read when the page is opened, never in the background.
	import Card from '../../../../../lib/Card.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import { ENGINES, type Engine } from '../../../../../lib/preview/fleet/databases';

	let engine = $state<Engine>('postgres');
	const db = $derived(ENGINES[engine]);
	let slowOn = $state({ postgres: false, mysql: false, redis: true });
	let shown = $state(false);
	let readAt = $state(clock());
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();

	let slowCard: HTMLElement | undefined = $state();
	// The button that opened the dialog is gone once recording is on: focus goes to the card instead.
	function jobClosed() {
		setTimeout(() => document.activeElement === document.body && slowCard?.querySelector<HTMLElement>('h2')?.focus());
	}
	function clock() {
		return new Date().toLocaleTimeString('en-GB');
	}
	function choose(e: Engine) {
		engine = e;
		shown = false;
		readAt = clock();
	}
	async function turnOn() {
		const pg = engine === 'postgres';
		const which = engine;
		const ok = await risk?.ask({
			title: pg ? `Turn on slow queries for ${db.db}?` : `Turn on the slow log for ${db.db}?`,
			happens: pg ? 'Postgres needs one restart to record query times (pg_stat_statements). The database is away for a few seconds and open connections drop.' : 'MySQL starts recording queries that take more than 10 seconds. No restart is needed.',
			keeps: 'Your data is not changed.',
			confirm: pg ? `Turn on and restart ${db.db}` : 'Turn on slow log',
			code: pg
		});
		if (!ok) return;
		job?.run({
			title: pg ? 'Turning on slow queries' : 'Turning on the slow log',
			steps: pg ? ['Changing the setting', 'Restarting Postgres', 'Waiting for it to answer', 'Checking that it records'] : ['Changing the setting', 'Checking that it records'],
			done: 'Recording has started. The list fills as your app runs; these are example rows.',
			failed: 'It could not be turned on. The old settings are back and the database runs.',
			onDone: () => (slowOn[which] = true)
		});
	}
	const title = $derived(engine === 'redis' ? 'Slow log' : 'Slow queries');
</script>

<div class="bar">
	<ul class="chips" role="list" aria-label="Database">
		{#each Object.entries(ENGINES) as [key, e] (key)}
			<li><button type="button" class="chip" aria-pressed={engine === key} onclick={() => choose(key as Engine)}>{e.label} <span class="n">{e.db}</span></button></li>
		{/each}
	</ul>
	<p role="status">{preview.fail ? 'Not read:' : 'Read'} at {readAt}, when you opened this page.</p>
	<button type="button" onclick={() => (readAt = clock())}>Read again</button>
</div>
<p class="note">Nothing is read while this page is closed, so there is no history here.</p>

{#if preview.fail}
	<p class="unknown-note"><StatusIcon name="error" /> <b>{db.db} did not answer.</b> Its health is unknown. This does not mean it is down: check the service, then read again.</p>
{/if}

<dl class="strip">
	<div>
		<dt>{db.meter}</dt>
		<dd>{#if preview.fail}<span class="fig">Unknown</span>{:else}<span class="fig">{db.used} of {db.max}</span><meter min="0" max={db.max} value={db.used} aria-label="{db.meter}: {db.used} of {db.max}"></meter>{/if}</dd>
	</div>
	{#each db.figures as [label, value, sub] (label)}
		<div><dt>{label}</dt><dd><span class="fig">{preview.fail ? 'Unknown' : value}</span><span class="small">{sub}</span></dd></div>
	{/each}
</dl>

{#if !preview.fail}
	<Card id="found" title="What we found" landmark={false}>
		<ul class="found" role="list">
			{#each db.findings as f (f.what)}
				<li>
					<StatusIcon name={f.tone} />
					<span><b>{f.word}.</b> {f.what}{#if f.do}<span class="do"><b>Try:</b> {f.do}</span>{/if}</span>
				</li>
			{/each}
		</ul>
	</Card>
{/if}

<div class="stack slow" bind:this={slowCard}>
	<Card id="slow" {title} landmark={false} subpage>
		{#snippet actions()}
			{#if slowOn[engine] && !preview.fail}<button type="button" aria-pressed={shown} onclick={() => (shown = !shown)}>{shown ? 'Hide query text' : 'Show query text'}</button>{/if}
		{/snippet}
		{#if preview.fail}
			<p class="note">Unknown: the database did not answer.</p>
		{:else if !slowOn[engine]}
			<p>Off. {engine === 'postgres' ? 'Postgres does not record query times until pg_stat_statements is turned on, which needs one restart.' : 'MySQL’s slow log is off by default. It can be turned on while it runs.'}</p>
			<button type="button" class="primary" onclick={turnOn}>{engine === 'postgres' ? 'Turn on slow queries…' : 'Turn on slow log…'}</button>
		{:else}
			<p class="note">Query text can hold personal data, so it is {shown ? 'shown only until you leave this page' : 'hidden'}. Only administrators can show it.</p>
			<ResponsiveTable
				caption={title}
				hideCaption
				cardsWhenTight
				columns={[
					{ key: 'q', label: 'Query' },
					{ key: 'app', label: 'Project' },
					{ key: 'times', label: 'Times run' },
					{ key: 'avg', label: 'Usual time' },
					{ key: 'worst', label: 'Slowest' }
				]}
				rows={db.slow}
				rowKey={(q) => q.q}
				rowLabel={(q) => q.q}
				empty="No slow query recorded."
			>
				{#snippet cell(q, key)}
					{#if key === 'q'}{#if shown}<code class="brk">{q.q}</code>{:else}<span class="hidden">Query {db.slow.indexOf(q) + 1} (text hidden)</span>{/if}
					{:else}{q[key as keyof typeof q]}{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}
	</Card>
</div>

<RiskDialog bind:this={risk} />
<div onclosecapture={jobClosed}><RunDialog bind:this={job} /></div>

<style>
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.75rem;
		margin: 0 0 0.375rem;
	}
	.bar p {
		margin: 0 0 0 auto;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	@media (max-width: 56.24rem) {
		.bar p {
			margin-left: 0;
		}
	}
	.strip .fig {
		min-height: 2rem;
	}
	.found {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.found li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr);
		gap: 0.625rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	.found li:first-child {
		padding-top: 0;
	}
	.found li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.do {
		display: block;
		color: var(--muted);
	}
	.slow {
		margin-top: 1.125rem;
	}
	.hidden {
		color: var(--muted);
	}
</style>
