<script lang="ts">
	// Service > Logs (plan 0011 step 4): the live output of the live version, on demand (nothing is read while no
	// one watches), and a search over the most recent lines of one or every service. Lines are cleaned and the
	// app's secret values removed by the server.
	import { goto } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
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

	async function search(e: SubmitEvent) {
		e.preventDefault();
		if (searching) return;
		qError = '';
		if (!query.trim()) {
			qError = 'Enter the text to look for.';
			await tick();
			document.getElementById('q')?.focus();
			return;
		}
		searching = true;
		searchStatus = 'Searching…';
		try {
			const n = Number(tail);
			result = await runAction<SearchResult>('logs.search', { query, literal, tail: n, ...(everywhere ? {} : { services: [ctx.ref], ...(searchInstance ? { instance: searchInstance } : {}) }) });
			const m = result.matches.length;
			searchStatus = `${m}${result.truncated ? '+' : ''} matching ${m === 1 ? 'line' : 'lines'} in ${result.services.length} ${result.services.length === 1 ? 'service' : 'services'}.`;
		} catch (err) {
			searchStatus = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			qError = err.code === 'network' ? 'Could not reach the server.' : err.message;
			await tick();
			document.getElementById('q')?.focus();
		} finally {
			searching = false;
		}
	}
	type Match = SearchResult['matches'][number] & { i: number };
	const matches = $derived((result?.matches ?? []).map((m, i) => ({ ...m, i })) as Match[]);
	const notes = $derived((result?.services ?? []).filter((s) => s.note));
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

<Card id="search" title="Search recent output" testid="log-search">
	<form novalidate onsubmit={search}>
		<Field id="q" label="Look for" bind:value={query} autocomplete="off" maxlength={200} error={qError} hint="Plain text, or a regular expression (RE2) when the box below is unticked. Case is ignored." />
		<label class="chk"><input type="checkbox" bind:checked={literal} /> Plain text</label>
		<label class="chk"><input type="checkbox" bind:checked={everywhere} /> Search every service, not only {ctx.ref}</label>
		{#if containers.length > 1 && !everywhere}
			<div class="field">
				<label for="search-instance">Container to search</label>
				<select id="search-instance" bind:value={searchInstance}>
					<option value="">ServerDock picks one (web.1, or one that runs)</option>
					{#each containers as c (c.name)}<option value={c.name}>{c.name}{c.state === 'running' ? '' : ` (${c.state})`}</option>{/each}
				</select>
			</div>
		{/if}
		<div class="field">
			<label for="tail">Lines to read from each service</label>
			<select id="tail" bind:value={tail}>
				<option value="200">The last 200</option>
				<option value="1000">The last 1,000</option>
				<option value="5000">The last 5,000</option>
			</select>
		</div>
		<div class="actions"><button type="submit" class="primary" aria-disabled={searching ? 'true' : undefined}>{searching ? 'Searching…' : 'Search'}</button></div>
	</form>
	<p role="status" class="small" data-testid="search-status">{searchStatus}</p>
	{#if result}
		{#each notes as n (n.service)}<p class="note"><span aria-hidden="true">◌</span> {n.service}: {n.note}</p>{/each}
		<ResponsiveTable
			caption="Matching lines, oldest first"
			columns={[
				{ key: 'service', label: 'Service' },
				{ key: 'line', label: 'Line' }
			]}
			rows={matches}
			rowKey={(m: Match) => m.i}
			rowLabel={(m: Match) => m.service}
			empty="No line matched."
		>
			{#snippet cell(m: Match, key: string)}
				{#if key === 'service'}{m.service}{:else}<code class="line">{m.line}</code>{/if}
			{/snippet}
		</ResponsiveTable>
		{#if result.truncated}<p class="note">More lines matched than the 500 shown. Narrow the search.</p>{/if}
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
	.line {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
