<script lang="ts">
	// Database › Data (plan 0047): the tables and rows of PostgreSQL and MySQL, the keys of Redis, read through an
	// account that cannot change them. Rows, keys and values ask for a fresh code, stay only while the page is open, and
	// are shown as text only.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { ApiError, Cancelled, actionCall, runAction, setStepUpHandler, withStepUp, type ActionInput, type ActionName } from '../../../../../../lib/api';
	import Card from '../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import ExplorerCell from '../../../../../../lib/ExplorerCell.svelte';
	import Field from '../../../../../../lib/Field.svelte';
	import NeedsAdmin from '../../../../../../lib/NeedsAdmin.svelte';
	import PageHeading from '../../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../../../lib/StepUpDialog.svelte';
	import { LAST_OFFSET, PAGE, bytes, ttl, type Key, type KeyOut, type Keys, type Rows, type Table, type Tables } from '../../../../../../lib/explorer';
	import { isAdmin } from '../../../../../../lib/me.svelte';

	const PROMISE =
		"It cannot change your app's tables. ServerDock writes every query itself and runs it in a read-only transaction; the account alone could still make temporary tables, large objects and notifications.";

	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	let view: Tables | undefined = $state();
	/** Where something was asked from: what failed and what is waited for are said there. */
	type Place = 'page' | 'switch' | 'rows' | 'keys' | 'key';
	let problem: { at: Place; text: string } | undefined = $state();
	let waiting: { at: Place; text: string } | undefined = $state();
	let status = $state('');
	let note = $state('');
	let busy = $state(false);
	/** While the explorer is turned on or off nothing else is asked: a newer request would drop its answer. */
	let switching = $state(false);
	let stepUp: StepUpDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stateHeading: HTMLElement | undefined = $state();

	let table: Table | undefined = $state();
	let rows: Rows | undefined = $state();
	let caption: HTMLTableCaptionElement | undefined = $state();

	let pattern = $state('');
	let asked = '';
	let keys: Key[] = $state([]);
	let cursor = $state('');
	let searched = $state(false);
	let cutShort = $state(false);
	let key: Key | undefined = $state();
	let value: KeyOut['value'] | undefined = $state();
	let keyHeading: HTMLHeadingElement | undefined = $state();

	let ctrl: AbortController | undefined;
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
	});
	onMount(() => setStepUpHandler((why, verb) => stepUp!.ask(why, verb)));
	$effect(() => {
		void ref;
		untrack(() => {
			view = undefined;
			forget();
			if (isAdmin()) void load();
		});
	});

	/** Drops everything that was read. */
	function forget() {
		ctrl?.abort();
		table = rows = key = value = undefined;
		keys = [];
		cursor = pattern = asked = '';
		searched = cutShort = false;
		problem = waiting = undefined;
		note = '';
	}

	const say = (text: string) => {
		status = '';
		void tick().then(() => (status = text));
	};

	/**
	 * Runs one request at a time: a newer one ends the older. Returns undefined when nothing is to be shown of it.
	 * `why` and `verb` are what the code's dialog says it is for.
	 */
	async function ask<T, N extends ActionName = ActionName>(action: N, input: ActionInput<N>, at: Place, shown = '', why = '', verb = 'Confirm'): Promise<T | undefined> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		problem = undefined;
		waiting = shown ? { at, text: shown } : undefined;
		busy = true;
		try {
			const out = await withStepUp(() => runAction<T>(...actionCall(action, input, c.signal)), why, verb);
			return c === ctrl ? out : undefined;
		} catch (e) {
			if (c !== ctrl || c.signal.aborted) return;
			if (e instanceof Cancelled) say('Cancelled. Nothing was done.');
			else {
				// Turning on or off is near the top, where the page's own banner is.
				problem = { at: at === 'switch' ? 'page' : at, text: e instanceof ApiError ? e.message : 'It could not be read.' };
				say(problem.text);
			}
		} finally {
			if (c === ctrl) {
				busy = false;
				waiting = undefined;
			}
		}
	}

	/** Brings a failure, or what is waited for, into view and leaves the focus where it is. */
	const inSight = (node: HTMLElement) => node.scrollIntoView({ block: 'nearest' });

	async function load() {
		const out = await ask<Tables, 'explorer.tables'>('explorer.tables', { service: ref }, 'page');
		if (out) view = out;
		return out;
	}

	async function turn(on: boolean) {
		if (busy || switching) return;
		const of = `the data explorer of ${ref}`;
		if (
			!on &&
			!(await confirm!.ask({
				title: `Turn off ${of}?`,
				lines: [
					'The account serverdock_reader is removed from this database. Your tables and data stay.',
					...(view?.engine === 'postgres' ? ['If somebody gave that account something of its own, it is not removed: it can no longer sign in and keeps it.'] : [])
				],
				confirm: 'Turn off and remove the account',
				danger: true
			}))
		)
			return;
		switching = true;
		say(on ? 'Turning it on…' : 'Turning it off…');
		try {
			await turnNow(on, of);
		} finally {
			switching = false;
		}
	}

	async function turnNow(on: boolean, of: string) {
		const out = await ask<{ note?: string }, 'explorer.enable' | 'explorer.disable'>(
			on ? 'explorer.enable' : 'explorer.disable',
			{ service: ref },
			'switch',
			on ? 'Turning it on…' : 'Turning it off…',
			on ? `to turn on ${of}, which adds an account to the database` : `to turn off ${of} and remove its account`,
			on ? 'Turn on' : 'Turn off'
		);
		if (!out) return;
		forget();
		note = out.note ?? '';
		const now = await load();
		if (!now) return;
		say(`The data explorer is ${now.enabled ? 'on' : 'off'}.${note ? ` ${note}.` : ''}`);
		await tick();
		stateHeading?.focus();
	}

	async function readRows(t: Table, offset: number) {
		if (switching) return;
		if (t !== table) rows = undefined;
		table = t;
		say('Reading rows…');
		const out = await ask<Rows, 'explorer.rows'>('explorer.rows', { service: ref, schema: t.schema, table: t.name, offset }, 'rows', 'Reading rows…', `to show rows of ${full(t)} in ${ref}`, 'Show rows');
		if (!out) return;
		if (out.account_missing) return void (await load());
		rows = out;
		say(out.rows.length ? `Rows ${out.offset + 1} to ${out.offset + out.rows.length}` : 'No rows to show.');
		await tick();
		caption?.focus();
	}

	async function search(more: boolean) {
		if (switching || (more && busy)) return;
		if (!more) {
			asked = pattern;
			keys = [];
			cursor = '';
			key = value = undefined;
			searched = false;
		}
		say('Reading keys…');
		const out = await ask<Keys, 'explorer.keys'>('explorer.keys', { service: ref, pattern: asked, cursor: more ? cursor : '' }, 'keys', 'Reading keys…', `to list keys of ${ref}`, 'Show keys');
		if (!out) return;
		if (out.account_missing) return void (await load());
		keys = more ? [...keys, ...out.keys] : out.keys;
		cursor = out.cursor && out.cursor !== '0' ? out.cursor : '';
		cutShort = !!out.cut_short;
		searched = true;
		say(`${keys.length} ${keys.length === 1 ? 'key' : 'keys'} listed${cursor ? ', more can be looked for' : ''}.`);
	}

	async function open(k: Key) {
		if (switching) return;
		key = k;
		value = undefined;
		say('Reading the key…');
		const out = await ask<KeyOut, 'explorer.key'>('explorer.key', { service: ref, key: k.id ?? '' }, 'key', 'Reading the key…', `to show a key of ${ref}`, 'Show key');
		if (!out) return;
		if (out.account_missing) return void (await load());
		value = out.value;
		say('The key is shown.');
		await tick();
		keyHeading?.focus();
	}

	/** The pager's buttons: held while something is read, without losing the focus. */
	function turnPage(offset: number, held: boolean) {
		if (!held) void readRows(table!, offset);
	}

	const off = (held: boolean) => (held ? 'true' : undefined);
	const pinned = $derived(rows ? rows.columns.findIndex((c) => c.key) : -1);
	const kindWord = (t: Table) => (t.kind === 'table' ? '' : t.kind);
	const full = (t: Table) => (view?.engine === 'postgres' || t.schema !== page.params.name ? `${t.schema}.${t.name}` : t.name);
	const why = (t: Table) =>
		t.reason === 'owner'
			? 'not opened: it, its schema or something it reads belongs to a database role that is not a superuser, and reading it could run that role’s code with the right to read everything'
			: 'not opened: it reads from another server';
	const about = (n: number) => (n < 0 ? '' : `about ${n.toLocaleString('en')} rows`);
</script>

<svelte:head>
	<title>Data · {ref} · Databases · ServerDock</title>
</svelte:head>

{#snippet told(at: Place)}
	{#if waiting?.at === at}<p class="word" use:inSight>{waiting.text}</p>{/if}
	{#if problem?.at === at}<p class="banner" use:inSight><StatusIcon name="warn" /> {problem.text}</p>{/if}
{/snippet}

{#if !isAdmin()}
	<NeedsAdmin />
{:else}
	<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/databases">Databases</a></li><li><a href="/databases/{ref}">{ref}</a></li><li aria-current="page">Data</li></ol></nav>
	<PageHeading>Data of {ref}</PageHeading>
	<p class="sr" role="status">{status}</p>

	{#if problem?.at === 'page'}<p class="banner" use:inSight><StatusIcon name="warn" /> {problem.text}</p>{/if}
	{#if view?.old_account_kept && (!view.enabled || view.account_missing)}<p class="banner" data-testid="old-account"><StatusIcon name="warn" /> The old read-only account was not removed, because it owns something or has rights in a database that takes no connections. It cannot sign in. Turning the explorer on names what it owns.</p>{/if}

	{#if !view}
		{#if !problem}<p>Loading…</p>{:else}<p><button type="button" onclick={() => void load()}>Try again</button></p>{/if}
	{:else if !view.enabled || view.account_missing}
		<Card id="explorer-off" title="The data explorer is off">
			<h3 class="sr" tabindex="-1" bind:this={stateHeading}>The data explorer is off</h3>
			{#if view.account_missing}<p><StatusIcon name="warn" /> The read-only account is missing (after a restore, an upgrade or a switch to an older volume, or somebody changed it).</p>{/if}
			<p>Turning it on adds an account named <code>serverdock_reader</code> to this database.</p>
			<p>{PROMISE}</p>
			<div class="actions">
				<button type="button" class="primary" aria-disabled={off(busy || switching)} onclick={() => void turn(true)}>{view.account_missing ? 'Turn on again' : 'Turn on the data explorer'}</button>
				{#if view.old_account_kept || view.account_missing}<button type="button" aria-disabled={off(busy || switching)} onclick={() => void turn(false)}>Turn off and remove the account</button>{/if}
			</div>
			{@render told('switch')}
		</Card>
	{:else}
		<h2 class="sr" tabindex="-1" bind:this={stateHeading}>The data explorer is on</h2>
		<p>{PROMISE} Reading rows, keys and values asks for a code from your authenticator app, and again after 5 minutes.</p>
		<div class="actions"><button type="button" aria-disabled={off(busy || switching)} onclick={() => void turn(false)}>Turn off and remove the account</button></div>
		{@render told('switch')}

		{#if view.engine === 'redis'}
			<Card id="keys" title="Keys">
				<p>Database 0 only: keys that an app keeps in another numbered database are not listed.</p>
				<form onsubmit={(e) => (e.preventDefault(), void search(false))}>
					<Field id="key-pattern" label="Pattern (empty: every key)" bind:value={pattern} maxlength={200} autocomplete="off" hint="As Redis matches it: * for any text, ? for one character." />
					<div class="actions"><button type="submit" class="primary" aria-disabled={off(switching)}>Show keys</button></div>
				</form>
				{#if searched && !keys.length}<p>{cursor ? 'No key found yet.' : 'No key matches.'}</p>{/if}
				{#if keys.length}
					<ul class="keys" role="list">
						{#each keys as k, i (i)}
							<li>
								{#if k.id}<button type="button" class="link" aria-disabled={off(switching)} aria-current={key === k ? 'true' : undefined} onclick={() => void open(k)}><bdi dir="auto">{k.name}</bdi></button>{:else}<bdi dir="auto">{k.name}</bdi> <span class="word">(too long to open)</span>{/if}
								<span class="word">{k.type}{k.binary ? ', binary name' : ''}, {ttl(k.ttl_ms)}</span>
							</li>
						{/each}
					</ul>
				{/if}
				{#if cutShort}<p><StatusIcon name="warn" /> Some keys of this step were left out, because the answer was full or the time was up. A narrower pattern finds them.</p>{/if}
				{#if cursor}<div class="actions"><button type="button" aria-disabled={off(busy || switching)} onclick={() => void search(true)}>Look for more keys</button></div>{/if}
				{@render told('keys')}
			</Card>
			{#if key}
				<section aria-labelledby="key-title">
					<h2 id="key-title" tabindex="-1" bind:this={keyHeading}>Key <bdi dir="auto">{key.name}</bdi></h2>
					{@render told('key')}
					{#if value}
						<p>{value.type}, {ttl(value.ttl_ms)}, {bytes(value.bytes)}{value.type === 'string' ? '' : `, ${value.count.toLocaleString('en')} elements`}.</p>
						{#if value.type === 'string'}
							<p><ExplorerCell cell={value.value} /></p>
						{:else if value.count_only}
							<p>The elements are too large to be fetched: only the count is shown.</p>
						{:else if value.items.length}
							<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls is reached by the keyboard) -->
							<div class="scroll" role="region" aria-label="Elements of the key" tabindex="0">
								<table>
									<caption class="sr">Elements of the key</caption>
									<thead><tr><th scope="col">Number</th>{#if value.items[0].name}<th scope="col">{value.type === 'zset' ? 'Score' : value.type === 'stream' ? 'Entry' : 'Field'}</th>{/if}<th scope="col">Value</th></tr></thead>
									<tbody>
										{#each value.items as item, i (i)}
											<tr><th scope="row">{i + 1}</th>{#if value.items[0].name}<td><ExplorerCell cell={item.name} /></td>{/if}<td><ExplorerCell cell={item.value} /></td></tr>
										{/each}
									</tbody>
								</table>
							</div>
							{#if value.items.length < value.count}<p>The first {value.items.length} of {value.count.toLocaleString('en')} elements. Use your own client to see the others.</p>{/if}
						{:else}
							<p>No element is shown.</p>
						{/if}
					{/if}
				</section>
			{/if}
		{:else}
			<Card id="tables" title="Tables and views">
				{#if !view.tables.length}<p>No table or view.</p>{/if}
				<ul class="tables" role="list">
					{#each view.tables as t (`${t.schema}\u0000${t.name}`)}
						<li>
							{#if t.openable}<button type="button" class="link" aria-disabled={off(switching)} aria-current={table === t ? 'true' : undefined} onclick={() => void readRows(t, 0)}><bdi dir="auto">{full(t)}</bdi></button>{:else}<bdi dir="auto">{full(t)}</bdi>{/if}
							<span class="word">{[kindWord(t), t.openable ? about(t.estimate) : why(t)].filter(Boolean).join(', ')}</span>
						</li>
					{/each}
				</ul>
				{#if view.cut}<p><StatusIcon name="warn" /> Only the first 500 are listed.</p>{/if}
				<p>Opening a view runs its query.</p>
			</Card>
			{#if table}
				<section aria-labelledby="rows-title">
					<h2 id="rows-title">Rows of <bdi dir="auto">{full(table)}</bdi></h2>
					{#if rows}
						{#if rows.row_security}<p><StatusIcon name="warn" /> Rows can be hidden by the database's own rules.{rows.rows.length ? '' : ' No row here does not mean that the table is empty.'}</p>{/if}
						{#if rows.no_primary_key}<p>There is no primary key: rows can repeat or be missing between pages.</p>{/if}
						{#if rows.columns_left}<p>{rows.columns_left} more {rows.columns_left === 1 ? 'column is' : 'columns are'} not shown.</p>{/if}
						<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls is reached by the keyboard) -->
						<div class="scroll" role="region" aria-label="Table {full(table)}" tabindex="0">
							<table>
								<caption tabindex="-1" bind:this={caption}>
									{rows.rows.length ? `Rows ${rows.offset + 1} to ${rows.offset + rows.rows.length}` : 'No rows to show'}{rows.estimate >= 0 ? `, ${about(rows.estimate)} in all` : ''}
								</caption>
								<thead><tr>{#each rows.columns as c, i (i)}<th scope="col" class:pin={i === pinned}><bdi dir="auto">{c.name}</bdi> <span class="word">{c.type}{c.key ? ', key' : ''}</span></th>{/each}</tr></thead>
								<tbody>
									{#each rows.rows as row, r (r)}
										<tr>
											{#each row ?? [] as cell, i (i)}
												{#if rows.columns[i]?.key}<th scope="row" class:pin={i === pinned}><ExplorerCell {cell} /></th>{:else}<td><ExplorerCell {cell} /></td>{/if}
											{/each}
										</tr>
									{/each}
								</tbody>
							</table>
						</div>
						{#if rows.cut_short}<p><StatusIcon name="warn" /> Cut after {rows.rows.length} rows: the answer was full. The next page goes on after them.</p>{/if}
						<p>
							{#if !rows.more && !rows.cut_short}There are no more rows.
							{:else if rows.offset >= LAST_OFFSET}More rows exist. At most 10,000 rows can be looked through here: use your own client to go further.
							{:else}More rows exist.{/if}
						</p>
						<div class="actions">
							<button type="button" aria-disabled={off(busy || switching || rows.offset === 0)} onclick={() => turnPage(Math.max(0, rows!.offset - PAGE), rows!.offset === 0 || busy)}>Previous rows</button>
							<button type="button" aria-disabled={off(busy || switching || !(rows.more || rows.cut_short) || rows.offset >= LAST_OFFSET)} onclick={() => turnPage(Math.min(LAST_OFFSET, rows!.offset + (rows!.cut_short ? rows!.rows.length : PAGE)), busy || !(rows!.more || rows!.cut_short) || rows!.offset >= LAST_OFFSET)}>Next rows</button>
						</div>
					{:else}
						<div class="actions"><button type="button" aria-disabled={off(busy || switching)} onclick={() => turnPage(0, busy)}>Show the rows</button></div>
					{/if}
					{@render told('rows')}
				</section>
			{/if}
		{/if}
	{/if}
{/if}

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />

<style>
	.keys,
	.tables {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.keys li,
	.tables li {
		padding-block: 0.25rem;
		overflow-wrap: anywhere;
	}
	.word {
		font-style: italic;
		font-weight: 400;
	}
	button.link {
		text-align: left;
		overflow-wrap: anywhere;
		max-width: 100%;
	}
	/* The page itself never scrolls sideways: the table does, in its own box. */
	.scroll {
		max-width: 100%;
		max-height: 70vh;
		overflow: auto;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		/* A focused cell is not left under the header. */
		scroll-padding-top: 7rem;
		scroll-padding-left: min(6.5rem, 35%);
		container-type: inline-size;
	}
	/* separate: a sticky cell keeps its border. */
	table {
		border-collapse: separate;
		border-spacing: 0;
	}
	thead th {
		position: sticky;
		top: 0;
		z-index: 1;
		background: var(--surface);
	}
	.pin {
		position: sticky;
		left: 0;
		max-width: 40vw;
		background: var(--surface);
	}
	tbody .pin {
		z-index: 1;
	}
	thead .pin {
		z-index: 2;
	}
	/* A narrow box with large text: a pinned column would take most of it. */
	@container (max-width: 15rem) {
		.pin {
			left: auto;
		}
	}
	caption {
		text-align: left;
		padding: 0.25rem 0.5rem;
		font-weight: 600;
	}
	th,
	td {
		border: 1px solid var(--field);
		padding: 0.25rem 0.5rem;
		text-align: left;
		vertical-align: top;
		min-width: 6rem;
		max-width: 24rem;
	}
</style>
