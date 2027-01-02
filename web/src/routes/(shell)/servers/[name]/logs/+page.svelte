<script lang="ts">
	import { screen } from '../../../../../lib/screen.svelte';
	import Filters from '../../../../../lib/Filters.svelte';
	// The server's own logs (plan 0049 S6). Opening a source is in the activity log; the lines are read by an account that
	// can only read them, and ServerDock's known secrets are hidden. Following asks every three seconds, only while it shows.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { ApiError, runAction } from '../../../../../lib/api';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import { readServices, type HostLogs } from '../../../../../lib/host/jobs';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { loadErrorMessage } from '../../../../../lib/services';

	type Range = '15m' | '1h' | '24h' | '7d' | '30d' | 'all';
	const asked = page.url.searchParams.get('unit');
	let source = $state(asked ? 'service' : 'serverdock');
	let unit = $state(asked ?? '');
	let range = $state<Range>(asked ? '24h' : '1h');
	let level = $state('all');
	let query = $state('');
	let units: string[] = $state(asked ? [asked] : []);
	let out: HostLogs | undefined = $state();
	let lines: HostLogs['lines'] = $state([]);
	let token = '';
	let error = $state('');
	let said = $state('');
	let loading = $state(false);
	let follow = $state(false);
	let box: HTMLElement | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let wait: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;
	const KEEP = 2000; // lines kept in the page while following

	const SOURCES = [
		['serverdock', 'ServerDock'],
		['docker', 'Docker'],
		['signins', 'Sign-ins (SSH and sudo)'],
		['kernel', 'Kernel'],
		['service', 'One service']
	];
	const RANGES: [Range, string][] = [
		['15m', 'Last 15 minutes'],
		['1h', 'Last hour'],
		['24h', 'Last 24 hours'],
		['7d', 'Last 7 days'],
		['30d', 'Last 30 days'],
		['all', 'All that is kept']
	];
	const search = () => (query.trim() ? { search: query.trim() } : {});

	async function open() {
		clearTimeout(timer);
		clearTimeout(wait);
		ctrl?.abort();
		if (source === 'service' && !unit) {
			lines = [];
			out = undefined;
			return;
		}
		const c = (ctrl = new AbortController());
		loading = true;
		error = '';
		try {
			const r = await runAction<HostLogs>('host.logs', { source, range, level, ...(source === 'service' ? { unit } : {}), ...search() }, c.signal);
			if (c !== ctrl) return;
			out = r;
			lines = r.lines;
			token = r.token;
			said = `${r.lines.length} ${r.lines.length === 1 ? 'line' : 'lines'}.`;
			await toEnd();
			if (follow) plan();
		} catch (e) {
			if (c !== ctrl) return;
			const m = await loadErrorMessage(e);
			if (m === undefined) return;
			error = m;
			out = undefined;
			lines = [];
			follow = false;
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	/** The text is searched a moment after the typing stops: each search opens the logs again. */
	function typing() {
		clearTimeout(wait);
		wait = setTimeout(open, 600);
	}
	async function toEnd() {
		await tick();
		box?.scrollTo({ top: box.scrollHeight });
	}
	function plan() {
		clearTimeout(timer);
		if (follow && !document.hidden) timer = setTimeout(next, 3000);
	}
	async function next() {
		const c = ctrl;
		const atEnd = !box || box.scrollTop + box.clientHeight >= box.scrollHeight - 24;
		try {
			const r = await runAction<HostLogs>('host.logs_follow', { token, level, ...search() }, c?.signal);
			if (c !== ctrl || !follow) return;
			token = r.token;
			error = '';
			if (r.lines.length) {
				lines = [...lines, ...r.lines].slice(-KEEP);
				// Somebody who scrolled up to read is left there.
				if (atEnd) await toEnd();
			}
		} catch (e) {
			if (c !== ctrl || !follow) return;
			const m = await loadErrorMessage(e);
			if (m === undefined) return;
			error = m;
			// The place in the logs is not known any more, or the server is busy: only a lost answer or a busy server is tried again.
			if (!(e instanceof ApiError) || (e.code !== 'network' && e.code !== 'rate_limited')) {
				follow = false;
				return;
			}
		}
		plan();
	}
	function toggle() {
		follow = !follow;
		clearTimeout(timer);
		if (follow) void (token && out ? next() : open());
	}
	const visible = () => (document.hidden ? clearTimeout(timer) : plan());
	const on = $derived(srv.jobs?.state === 'on');
	let first = true;
	$effect(() => {
		if (!on || !first) return;
		first = false;
		void open();
		readServices().then(
			(s) => (units = [...new Set([...units, ...s.services.map((u) => u.name)])].sort()),
			() => {} // the unit of the address stays in the list
		);
	});
	onMount(() => document.addEventListener('visibilitychange', visible));
	onDestroy(() => {
		follow = false;
		clearTimeout(timer);
		clearTimeout(wait);
		ctrl?.abort();
		document.removeEventListener('visibilitychange', visible);
	});

	const lvl = (p: number) => (p >= 0 && p <= 3 ? 'error' : p === 4 ? 'warn' : 'info');
	const WORD = { info: 'Info', warn: 'Warning', error: 'Error' };
	/** In the server's own time zone, as its clock shows it. */
	const fmt = $derived.by(() => {
		const o = { month: 'short', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' } as const;
		try {
			return new Intl.DateTimeFormat('en-GB', { ...o, timeZone: srv.host?.time_zone || 'UTC' });
		} catch {
			return new Intl.DateTimeFormat('en-GB', { ...o, timeZone: 'UTC' });
		}
	});
	const at = (iso: string) => {
		const d = new Date(iso);
		return Number.isNaN(d.getTime()) ? iso : fmt.format(d).replace(',', '');
	};
	/** The logs were kept for less time than was asked for. */
	const older = $derived.by(() => {
		const day: Partial<Record<Range, number>> = { '7d': 7, '30d': 30 };
		const n = day[range];
		if (!n || !lines.length || !out || out.truncated || query.trim() || level !== 'all') return '';
		const t = Date.parse(lines[0].time);
		return Date.now() - t < (n - 0.5) * 86_400_000 ? at(lines[0].time) : '';
	});
	function download() {
		const url = URL.createObjectURL(new Blob([lines.map((l) => `${l.time} ${WORD[lvl(l.priority)]} ${l.source}: ${l.text}`).join('\n') + '\n'], { type: 'text/plain' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = `server-${source === 'service' ? unit : source}.log`;
		a.click();
		URL.revokeObjectURL(url);
		said = `Downloaded the ${lines.length} lines shown.`;
	}
	function clear() {
		query = '';
		level = 'all';
		void open();
	}
</script>

<svelte:head><title>Logs · This server · ServerDock</title></svelte:head>

{#snippet searchBox()}
	<label class="grow"><span>Search</span><input type="search" bind:value={query} oninput={typing} maxlength="200" autocomplete="off" spellcheck="false" /></label>
{/snippet}

<JobsGate>
	<div class="filters">
		{#if !screen.wide}{@render searchBox()}{/if}
		<Filters active={(level === 'all' ? 0 : 1) + (source === 'service' ? 1 : 0)}>
			<label><span>Source</span><select bind:value={source} onchange={open}>{#each SOURCES as [id, label] (id)}<option value={id}>{label}</option>{/each}</select></label>
			{#if source === 'service'}<label><span>Service</span><select bind:value={unit} onchange={open}>{#if !unit}<option value="">Choose a service</option>{/if}{#each units as u (u)}<option value={u}>{u}</option>{/each}</select></label>{/if}
			<label><span>Time</span><select bind:value={range} onchange={open}>{#each RANGES as [id, label] (id)}<option value={id}>{label}</option>{/each}</select></label>
			<label><span>Level</span><select bind:value={level} onchange={open}><option value="all">All lines</option><option value="warning">Warnings and errors</option><option value="error">Errors only</option></select></label>
		</Filters>
		{#if screen.wide}{@render searchBox()}{/if}
	</div>

	<Card id="journal" title="Log" landmark={false}>
		{#snippet actions()}
			<button type="button" aria-pressed={follow} onclick={toggle} disabled={source === 'service' && !unit}>Follow</button>
			<button type="button" onclick={download} disabled={!lines.length}>Download<span class="sr"> the lines shown</span></button>
		{/snippet}
		<p class="sr" role="status">{loading ? 'Reading the logs…' : follow ? 'Following new lines.' : said}</p>
		<div role="alert">{#if error}<p><StatusIcon name="error" /> {error} <button type="button" onclick={open}>Open them again</button></p>{/if}</div>
		{#if out && !out.persistent}<p class="older"><StatusIcon name="info" /> This server keeps its logs only until it restarts.</p>
		{:else if older}<p class="older"><StatusIcon name="info" /> The server keeps no older lines: the oldest one is from {older}.</p>{/if}
		{#if out?.truncated}<p class="older"><StatusIcon name="info" /> There are more lines than these. Choose a shorter time or a search.</p>{/if}
		{#if lines.length}
			<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls is reachable with the keyboard) -->
			<ol class="log" role="list" tabindex="0" aria-label="Log lines" aria-busy={loading} bind:this={box}>
				{#each lines as l, i (i)}
					{const v = $derived(lvl(l.priority))}
					<li data-level={v}>
						<time class="t" datetime={l.time}>{at(l.time)}</time>
						<span class="v">{#if v !== 'info'}<StatusIcon name={v === 'error' ? 'error' : 'warn'} />{/if} {WORD[v]}</span>
						<span class="x"><span class="s">{l.source}</span> {l.text}</span>
					</li>
				{/each}
			</ol>
			<p class="hint">Times are the server's{srv.host?.time_zone ? ` (${srv.host.time_zone})` : ' (UTC)'}. Other programs can write their own secrets into these lines.</p>
		{:else if source === 'service' && !unit}<p class="note">Choose a service.</p>
		{:else if loading || (!out && !error)}<p class="note">Reading the logs…</p>
		{:else if out}
			<div class="none">
				<p>No lines match in this time.</p>
				{#if query || level !== 'all'}<button type="button" onclick={clear}>Clear the filters</button>{/if}
			</div>
		{/if}
	</Card>
</JobsGate>

<style>
	.filters {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	label {
		display: grid;
		gap: 0.25rem;
		min-width: 0;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.grow {
		flex: 1 1 14rem;
	}
	select,
	input {
		width: 100%;
		min-height: var(--target);
		padding: 0.25rem 0.75rem;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		background-color: var(--surface);
		color: var(--text);
		font: inherit;
		font-weight: 400;
	}
	select {
		padding-inline-end: 2.25rem;
	}
	@media (max-width: 56.24rem) {
		.filters label {
			flex: 1 1 9rem;
		}
		.filters .grow {
			flex: 1 1 0;
		}
	}
	.older {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 0.75rem;
		color: var(--muted);
	}
	.log {
		max-height: 30rem;
		overflow-y: auto;
		margin: 0;
		padding: 0.5rem 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		background: var(--bg);
		font: 0.8125rem/1.6 var(--mono);
	}
	li {
		display: grid;
		grid-template-columns: 8.5rem 6.5rem minmax(0, 1fr);
		gap: 0 0.75rem;
		padding: 0.125rem 0.875rem;
		overflow-wrap: anywhere;
	}
	li:hover {
		background: var(--surface-soft);
	}
	.t,
	.v,
	.s {
		color: var(--faint);
	}
	li:not([data-level='info']) .v {
		color: var(--text);
		font-weight: 600;
	}
	@media (max-width: 56.24rem) {
		li {
			grid-template-columns: 8.5rem minmax(0, 1fr);
			padding-block: 0.375rem;
			border-bottom: 1px solid var(--line);
		}
		.x {
			grid-column: 1 / -1;
		}
	}
	.none {
		padding: 1.5rem;
		border: 1px dashed var(--line-2);
		border-radius: 0.5rem;
		text-align: center;
	}
	.none p {
		margin: 0 0 0.75rem;
		color: var(--muted);
	}
</style>
