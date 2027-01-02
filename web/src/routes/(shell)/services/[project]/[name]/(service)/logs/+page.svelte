<script lang="ts">
	import Line from '../../../../../../../lib/Line.svelte';
	// Service > Logs (plan 0011 step 4): the live output of the live version, on demand (nothing is read while no
	// one watches), and a search over the most recent lines of one or every service. Lines are cleaned and the
	// app's secret values removed by the server.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import { arriveAt } from '../../../../../../../lib/arrive';
	import GuideLink from '../../../../../../../lib/GuideLink.svelte';
	import { docUrl } from '../../../../../../../lib/site';
	import { clockDiffers, fieldTime, linkFields, span, stamp, timeParams, yourTime } from '../../../../../../../lib/logtimes';
	import { ApiError, runAction, signedOutReason } from '../../../../../../../lib/api';
	import Card from '../../../../../../../lib/Card.svelte';
	import Field from '../../../../../../../lib/Field.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { liveLogsURL, type SearchResult } from '../../../../../../../lib/observe';

	const ctx = useService();
	const MAX_LINES = 1000;

	// Several containers (plan 0043): which one is read. '' leaves the choice to ServerDock (web.1, else a running one).
	const containers = $derived(ctx.service?.instances ?? []);
	let instance = $state('');
	let searchInstance = $state('');

	// ---- live ----
	let lines: string[] = $state([]);
	type Phase = 'idle' | 'connecting' | 'open' | 'ended';
	let phase = $state<Phase>('idle');
	let liveStatus = $state('');
	let ws: WebSocket | undefined;
	let pre: HTMLElement | undefined = $state();
	let follow = $state(true);
	let streamRef = '';
	const running = $derived(phase === 'open' || phase === 'connecting');

	function stop(why = 'Stopped. Nothing is read now.') {
		const s = ws;
		ws = undefined;
		if (s && s.readyState <= WebSocket.OPEN) s.close(1000, 'closed by the page');
		if (phase !== 'idle') {
			phase = 'ended';
			liveStatus = why;
		}
	}
	async function start() {
		stop();
		lines = [];
		phase = 'connecting';
		liveStatus = 'Connecting…';
		streamRef = ctx.ref;
		let s: WebSocket;
		try {
			s = new WebSocket(liveLogsURL(ctx.project, ctx.name, 200, instance));
		} catch {
			phase = 'ended';
			liveStatus = 'The live output could not be opened.';
			return;
		}
		ws = s;
		s.onopen = () => {
			if (ws !== s) return;
			phase = 'open';
			liveStatus = `Showing the live output of ${streamRef}${instance ? `, container ${instance}` : containers.length > 1 ? ', from web.1 or another container that runs; which one is not reported' : ''}. The newest ${MAX_LINES} lines are kept on this page.`;
		};
		s.onmessage = async (ev) => {
			if (ws !== s || typeof ev.data !== 'string') return;
			const add = ev.data.split('\n');
			if (add.length && add[add.length - 1] === '') add.pop();
			const next = lines.concat(add);
			lines = next.length > MAX_LINES ? next.slice(next.length - MAX_LINES) : next;
			if (follow) {
				await tick();
				if (pre) pre.scrollTop = pre.scrollHeight;
			}
		};
		s.onclose = async (ev) => {
			if (ws !== s) return;
			ws = undefined;
			phase = 'ended';
			if (ev.code === 1000 && ev.reason) liveStatus = `Ended: ${ev.reason}.`;
			else if (lines.length === 0 && ev.code === 1006) {
				// The upgrade was refused (no container, too many streams, signed out): ask the gate for the words.
				liveStatus = await refusal();
			} else liveStatus = 'The live output ended: the connection closed. Use Start live output to connect again.';
		};
	}
	/** Why a stream could not open, in the server's words (logs.live is the same gate the stream runs). */
	async function refusal(): Promise<string> {
		try {
			const g = await runAction<{ ready: boolean; note?: string }>('logs.live', { service: streamRef, ...(instance ? { instance } : {}) });
			return g.ready ? 'The live output could not be opened. Try again in a moment (at most 4 streams can be open at once).' : (g.note ?? 'This service has no container to show output from.');
		} catch (e) {
			if (e instanceof ApiError && e.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
				return '';
			}
			return e instanceof ApiError ? `The live output could not be opened: ${e.message}` : 'The live output could not be opened.';
		}
	}
	onDestroy(() => stop());
	function skipLog(e: MouseEvent) {
		e.preventDefault();
		document.getElementById('live-after')?.focus();
	}
	// Another service opened in the same page: the stream belongs to the old one.
	$effect(() => {
		const r = ctx.ref;
		if (streamRef && r !== streamRef) {
			stop('Stopped: another service was opened.');
			lines = [];
			phase = 'idle';
			liveStatus = '';
			instance = '';
			searchInstance = '';
		}
	});

	// ---- search ----
	let query = $state('');
	let literal = $state(true);
	let everywhere = $state(false);
	let tail = $state('1000');
	let qError = $state('');
	let searching = $state(false);
	let result: SearchResult | undefined = $state();
	let searchStatus = $state('');

	// By time (plan 0069). Both fields are UTC.
	let from = $state('');
	let to = $state('');
	let fromError = $state('');
	let toError = $state('');
	let fromEl: HTMLInputElement | undefined = $state();
	let toEl: HTMLInputElement | undefined = $state();
	const fromTime = $derived(fieldTime(from));
	const toTime = $derived(fieldTime(to));
	const own = $derived(yourTime(fromTime, toTime));
	const offset = $derived(ctx.service?.clock_offset_s ?? 0);
	/** Whether what is shown was asked by time, and without a text. */
	let timed = $state(false);
	let worded = $state(false);
	/** A refusal that is not about the text: it belongs to the form, not to a field. */
	let formError = $state('');

	// What was found belongs to another choice now.
	function forget() {
		result = undefined;
		searchStatus = '';
		asked++;
	}
	let asked = 0;
	$effect(() => {
		ctx.ref;
		untrack(forget);
	});

	function clearTimes() {
		from = to = fromError = toError = '';
		for (const el of [fromEl, toEl]) if (el) el.value = '';
	}

	async function refuse(id: string) {
		await tick();
		document.getElementById(id)?.focus();
	}

	function search(e: SubmitEvent) {
		e.preventDefault();
		void read();
	}

	async function read() {
		if (searching) return;
		qError = fromError = toError = formError = '';
		// A date without its time, or the other way round, leaves the value empty.
		const half = 'Enter the date and the time, or leave the field empty.';
		if (fromEl?.validity.badInput) fromError = half;
		if (toEl?.validity.badInput) toError = half;
		if (fromTime && fromTime.getTime() > Date.now() + Math.max(offset, 0) * 1000 + 1000) fromError = 'From is in the future.';
		if (fromTime && toTime && toTime < fromTime) toError = 'To is before From.';
		if (fromError || toError) return refuse(fromError ? 'from' : 'to');
		const byTime = !!fromTime || !!toTime;
		if (!query.trim() && !byTime) {
			qError = 'Enter a text or a time.';
			return refuse('q');
		}
		searching = true;
		searchStatus = 'Searching…';
		const mine = ++asked;
		const [since, until, text] = [fromTime, toTime, query.trim()];
		try {
			// With an end, the last lines before it are read: the number of lines is not a choice.
			const r = await runAction<SearchResult>('logs.search', { query, literal, ...(until ? {} : { tail: Number(tail) }), ...timeParams(since, until), ...(everywhere ? {} : { services: [ctx.ref], ...(searchInstance ? { instance: searchInstance } : {}) }) });
			if (mine !== asked) return;
			result = r;
			timed = byTime;
			worded = !!text;
			const m = r.matches.length;
			const count = `${m}${r.truncated ? '+' : ''}`;
			const services = `${r.services.length} ${r.services.length === 1 ? 'service' : 'services'}`;
			const lines = r.services.reduce((n, s) => n + s.searched, 0);
			const when = byTime ? ` ${span(since, until)}` : '';
			// The notes are not a live region: the status line sends a screen reader to them.
			const noted = !!r.note || r.services.some((s) => s.note);
			const said = byTime && !text ? `Read ${lines.toLocaleString('en-US')} ${lines === 1 ? 'line' : 'lines'}${when}.` : `${count} matching ${m === 1 ? 'line' : 'lines'} in ${services}${byTime ? `,${when}` : ''}.`;
			if (noted && lines === 0) searchStatus = `No lines shown${when}. See the notes below.`;
			else searchStatus = noted || r.truncated ? `${said} Not everything may be shown: see the notes below.` : said;
		} catch (err) {
			if (mine !== asked) return;
			searchStatus = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			const why = err.code === 'network' ? 'Could not reach the server.' : err.message;
			if (text && err.code === 'invalid_input') {
				qError = why;
				await refuse('q');
			} else formError = why;
		} finally {
			searching = false;
		}
	}

	// A link to a time fills the fields and reads once, each time it is followed (D5). The page is drawn after the
	// app is loaded, so the address itself is watched; a change of only the #part is not another link.
	let followed = '';
	$effect(() => {
		const search = page.url.search;
		untrack(() => {
			if (search === followed) return;
			followed = search;
			void followLink(page.url.searchParams);
		});
	});
	async function followLink(q: Pick<URLSearchParams, 'get' | 'has'>) {
		if (!q.has('since') && !q.has('until')) return;
		const fields = linkFields(q.get('since'), q.get('until'));
		await tick();
		forget();
		query = '';
		everywhere = false;
		searchInstance = q.get('instance') ?? '';
		if (page.url.hash === '#search') arriveAt('search');
		if (!fields) {
			clearTimes();
			searchStatus = 'The time in the link was not valid.';
			return;
		}
		({ from, to } = fields);
		await tick();
		if (searching) {
			searchStatus = 'A search is still running. Press Read when it ends.';
			return;
		}
		await read();
	}
	type Match = SearchResult['matches'][number] & { i: number };
	const matches = $derived((result?.matches ?? []).map((m, i) => ({ ...m, i })) as Match[]);
	const notes = $derived((result?.services ?? []).filter((s) => s.note));
	const differs = $derived(!!(offset && ctx.service?.server));
	const timeAbout = $derived(['time-hint', ...(own ? ['your-time'] : []), ...(differs ? ['clock-differs'] : [])].join(' '));
</script>

<Card id="live" title="Live output" subpage testid="live-logs">
	{#snippet actions()}
		<!-- One button whose words switch, so focus stays on it when the stream starts or stops. -->
		<button type="button" class={{ primary: !running }} data-testid="live-toggle" onclick={() => (running ? stop() : void start())}>{running ? 'Stop live output' : phase === 'ended' ? 'Start live output again' : 'Start live output'}</button>
	{/snippet}
	<p class="note">Nothing is read until you start the live output. Times come from the app's own lines; the output of the live version is shown, the newest last.</p>
	{#if containers.length > 1}
		<div class="field">
			<label for="live-instance">Container to read</label>
			<select id="live-instance" bind:value={instance} onchange={() => running && stop('Stopped: another container was chosen. Start the live output again.')}>
				<option value="">ServerDock picks one (web.1, or one that runs)</option>
				{#each containers as c (c.name)}<option value={c.name}>{c.name}{c.state === 'running' ? '' : ` (${c.state})`}</option>{/each}
			</select>
		</div>
	{/if}
	<p role="status" class="small" data-testid="live-status">{liveStatus}</p>
	<label class="chk"><input type="checkbox" bind:checked={follow} aria-describedby="follow-hint" data-testid="live-follow" /> Follow the newest line</label>
	<p id="follow-hint" class="hint">Untick it to stop the output scrolling by itself while you read.</p>
	<div class="logbox">
		<a class="skip-log" href="#live-after" data-testid="live-skip" onclick={skipLog}>Skip the live output</a>
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (focusable so the keyboard can scroll it) -->
		<pre class="log" bind:this={pre} tabindex="0" role="group" aria-label="Live output of {ctx.ref}" data-testid="live-output">{lines.length ? lines.join('\n') : phase === 'open' ? 'Waiting for output…' : 'No output shown.'}</pre>
		<p id="live-after" class="after" tabindex="-1">End of the live output.</p>
	</div>
</Card>

<Card id="search" title="Read or search output" testid="log-search">
	{#snippet actions()}
		<GuideLink href={docUrl('guides/app-logs/')} about="reading an app's output" />
	{/snippet}
	<form novalidate onsubmit={search}>
		<Field id="q" label="Look for" bind:value={query} autocomplete="off" maxlength={200} error={qError} hint="Plain text, or a regular expression (RE2) when the box below is unticked. Case is ignored. With a time it may be empty: every line is shown." />
		<label class="chk"><input type="checkbox" bind:checked={literal} /> Plain text</label>
		<label class="chk"><input type="checkbox" bind:checked={everywhere} onchange={forget} /> Search every service, not only {ctx.ref}</label>
		{#if containers.length > 1 && !everywhere}
			<div class="field">
				<label for="search-instance">Container to search</label>
				<select id="search-instance" bind:value={searchInstance} onchange={forget}>
					<option value="">ServerDock picks one (web.1, or one that runs)</option>
					{#each containers as c (c.name)}<option value={c.name}>{c.name}{c.state === 'running' ? '' : ` (${c.state})`}</option>{/each}
				</select>
			</div>
		{/if}
		<div class="times">
			<Field id="from" label="From (UTC)" type="datetime-local" step={1} bind:value={from} bind:el={fromEl} error={fromError} describedby={timeAbout} />
			<Field id="to" label="To (UTC)" type="datetime-local" step={1} bind:value={to} bind:el={toEl} error={toError} describedby={timeAbout} />
		</div>
		<p id="time-hint" class="hint">Both are optional. To includes that second. Times are by the clock of the server the app runs on.</p>
		{#if own}<p id="your-time" class="hint" data-testid="your-time">{own}</p>{/if}
		{#if differs}<p id="clock-differs" class="note" data-testid="clock-differs">The clock of {ctx.service?.server} is {clockDiffers(offset)}.</p>{/if}
		{#if toTime}
			<p class="hint" data-testid="tail-fixed">At most the last 1,000 lines up to that time.</p>
		{:else}
			<div class="field">
				<label for="tail">Lines to read from each service</label>
				<select id="tail" bind:value={tail}>
					<option value="200">The last 200</option>
					<option value="1000">The last 1,000</option>
					<option value="5000">The last 5,000</option>
				</select>
			</div>
		{/if}
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={searching ? 'true' : undefined}>{searching ? 'Searching…' : (from || to) && !query.trim() ? 'Read' : 'Search'}</button>
			<button type="button" onclick={clearTimes}>Clear times</button>
		</div>
		{#if formError}<p class="error" role="alert">{formError}</p>{/if}
	</form>
	<p role="status" class="small" data-testid="search-status">{searchStatus}</p>
	{#if result}
		{#if result.note}<p class="note"><span aria-hidden="true">◌</span> {result.note}</p>{/if}
		{#each notes as n (n.service)}<p class="note"><span aria-hidden="true">◌</span> {n.service}: {n.note}</p>{/each}
		<ResponsiveTable
			caption={timed && !worded ? 'Lines, oldest first' : 'Matching lines, oldest first'}
			columns={[
				...(timed ? [{ key: 'time', label: 'Time (UTC)' }] : []),
				{ key: 'service', label: 'Service', phone: 'row' },
				{ key: 'line', label: 'Line', phone: 'row' }
			]}
			rows={matches}
			rowKey={(m: Match) => m.i}
			rowLabel={(m: Match) => m.service}
			empty={notes.length || result.note ? 'No line to show. See the notes above.' : timed ? 'No lines.' : 'No line matched.'}
		>
			{#snippet phone(m: Match)}
				<Line facts={[m.time ? stamp(m.time) : '']}>
					{#snippet name()}{m.service}{/snippet}
					{#snippet note()}<code>{m.line}</code>{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(m: Match, key: string)}
				{#if key === 'time'}<span class="when">{m.time ? stamp(m.time) : ''}</span>{:else if key === 'service'}{m.service}{:else}<code class="line">{m.line}</code>{/if}
			{/snippet}
		</ResponsiveTable>
		{#if result.truncated}<p class="note">{timed ? 'More than 500 lines: the newest 500 are shown. Narrow the time or the search.' : 'More lines matched than the 500 shown. Narrow the search.'}</p>{/if}
	{/if}
</Card>

<style>
	.log {
		max-height: 28rem;
		min-height: 8rem;
		overflow: auto;
		margin: 0.5rem 0 0;
		padding: 0.75rem;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		background: var(--surface);
		font-size: 0.8125rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.log:focus-visible,
	.after:focus {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	/* A skip link past the output: hidden until it has focus, then in the flow above it. */
	.logbox {
		position: relative;
	}
	.skip-log {
		position: absolute;
		left: -100vw;
	}
	.skip-log:focus {
		position: static;
		margin: 0.5rem 0 0;
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		padding: 0 0.75rem;
		background: var(--bg);
		color: var(--text);
		border: 2px solid var(--field);
		border-radius: 0.5rem;
	}
	.after {
		margin: 0.5rem 0 0;
		font-size: 0.875rem;
		color: var(--muted);
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	select {
		min-height: var(--target);
		max-width: 100%;
	}
	.times {
		display: flex;
		flex-wrap: wrap;
		gap: 0 1rem;
	}
	.times > :global(.field) {
		flex: 1 1 15rem;
		max-width: 20rem;
		min-width: 0;
	}
	/* With seconds the browser's own width of such a field does not fit a 320 px page. */
	.times :global(input) {
		width: 100%;
		min-width: 0;
		padding-inline: 0.5rem;
	}
	.when {
		white-space: nowrap;
	}
	.line {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
