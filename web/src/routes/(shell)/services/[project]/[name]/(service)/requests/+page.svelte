<script lang="ts">
	import Row from '../../../../../../../lib/Line.svelte';
	import ActionRow from '../../../../../../../lib/ActionRow.svelte';
	// Service > Requests (plan 0040, B and G): the request log of the app, searched on demand, one
	// request with its trace, and the settings of the log and the request ID. The lines come from
	// strangers: they are shown as text only.
	import { visible } from '../../../../../../../lib/labels';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { ApiError, UNREACHABLE, giveUpAfter, runAction, signedOutReason, type ActionInput } from '../../../../../../../lib/api';
	import { goto } from '$app/navigation';
	import type { components } from '../../../../../../../lib/api-types';
	import Card from '../../../../../../../lib/Card.svelte';
	import CfLookup from '../../../../../../../lib/CfLookup.svelte';
	import Cut from '../../../../../../../lib/Cut.svelte';
	import Dialog from '../../../../../../../lib/Dialog.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import GuardRules from '../../../../../../../lib/GuardRules.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import { neutralName, consoleOff, OFF_SENTENCE, DECISIONS, FIELD_LABELS, focusStatus, reasonWord, takeViewedAddress, type Form } from '../../../../../../../lib/guard';
	import { GuardForm } from '../../../../../../../lib/guardform.svelte';
	import { can, isAdmin } from '../../../../../../../lib/me.svelte';
	import { cpu, mem } from '../../../../../../../lib/runtime';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { absolute } from '../../../../../../../lib/time';
	import { fieldTime } from '../../../../../../../lib/logtimes';

	type S = components['schemas'];
	type Line = S['RequestsSearchOutput']['lines'][number] & { row?: number };
	type Search = S['RequestsSearchOutput'];
	type Trace = S['RequestsTraceOutput'];
	type Zone = S['CfAnalyticsListOutput']['zones'][number];

	const ctx = useService();
	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	const canEdit = $derived(can('guard.set'));
	const g = new GuardForm(ctx);

	const blank = () => ({ from: '', to: '', status: '', method: '', address: '', id: '', path: '', decision: '', ray: '', query: '', literal: true, match_case: false });
	let filter = $state(blank());
	let asked: ActionInput<'requests.search'> = { service: '' };
	let result: Search | undefined = $state();
	let lines: Line[] = $state([]);
	let rows = 0; // a key of its own for each line: a sender can make two lines alike
	let searching = $state(false);
	let ctrl: AbortController | undefined;
	let zones: Zone[] = $state([]);

	let line: Line | undefined = $state();
	let trace: Trace | undefined = $state();
	let traceError = $state('');
	let tracing = $state(false);
	let detail: Dialog | undefined = $state();
	let rules: GuardRules | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	g.askSwitchOn = () => Promise.resolve( confirmDialog?.ask({ title: 'Switch the protection on again?', lines: [OFF_SENTENCE, 'Saving switches it on again, with all its settings and rules.'], confirm: 'Save and switch on' }));

	$effect(() => {
		const r = ref;
		untrack(() => {
			ctrl?.abort();
			result = undefined;
			lines = [];
			searching = false;
			// ShieldDock's "View requests" opens the page with an address filled in.
			filter = { ...blank(), address: takeViewedAddress() };
			void g.open(r).then(() => {
				if (filter.address && g.guard) void search();
			});
		});
	});
	onMount(() => {
		ctx.extraRefresh = () => {
			g.changes = [];
			void g.load();
			if (result) void search();
		};
		if (isAdmin()) runAction<S['CfAnalyticsListOutput']>('cf_analytics.list').then((z) => (zones = z.zones), () => {});
	});
	onDestroy(() => {
		ctrl?.abort();
		g.abort();
		ctx.extraRefresh = undefined;
	});

	const stamp = (d: Date | undefined) => d?.toISOString().replace(/\.\d{3}Z$/, 'Z');

	async function search(cursor?: string) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		searching = true;
		if (!cursor) {
			result = undefined;
			lines = [];
			const { from, to, literal, match_case, query, ...rest } = filter;
			asked = {
				service: ref,
				from: stamp(fieldTime(from)),
				to: stamp(fieldTime(to)),
				...Object.fromEntries(Object.entries(rest).filter(([, v]) => v.trim() !== '')),
				...(query ? { query, literal, match_case } : {})
			};
		}
		ctx.say('Searching…');
		try {
			const out = await runAction<Search>('requests.search', { ...asked, cursor }, AbortSignal.any([c.signal, giveUpAfter(40_000)]));
			if (c !== ctrl) return;
			result = out;
			const next = out.lines.map((l) => ({ ...l, row: ++rows }));
			lines = cursor ? [...lines, ...next] : next;
			ctx.say(`${lines.length} ${lines.length === 1 ? 'request' : 'requests'} shown.`);
			// the button that asked for more is gone with the last page
			if (cursor && (out.done || !out.cursor)) await focusStatus();
		} catch (e) {
			if (c !== ctrl || (e instanceof DOMException && e.name === 'AbortError')) return;
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			await ctx.alert(`The request log was not searched. ${e.code === 'network' ? UNREACHABLE : e.message}`);
		} finally {
			if (c === ctrl) searching = false;
		}
	}

	async function open(l: Line | undefined, id: string) {
		line = l;
		trace = undefined;
		traceError = '';
		detail?.open();
		if (!l) await follow(id);
	}
	async function follow(id: string) {
		if (tracing) return;
		tracing = true;
		traceError = '';
		const service = ref;
		try {
			const t = await runAction<Trace>('requests.trace', { id, service }, giveUpAfter(40_000));
			if (service !== ref) return;
			trace = t;
			line ??= t.line ?? undefined;
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			traceError = e.code === 'network' ? UNREACHABLE : e.message;
		} finally {
			tracing = false;
			await tick();
			document.getElementById('trace-out')?.focus();
		}
	}
	function traceTyped() {
		if (!filter.id.trim()) return ctx.alert('Enter a request ID first.', [{ id: 'q-id', text: 'Request ID' }]);
		void open(undefined, filter.id.trim());
	}

	function block(by: 'address' | 'country') {
		const l = line!;
		const value = by === 'address' ? l.address! : l.country || l.country_from_cloudflare!;
		detail?.close();
		rules?.openNew(by === 'address' ? { name: neutralName('Blocked address'), cidrs: value } : { name: `Block ${value}`, countries: value }, 24);
	}

	async function saveLog(e: Event) {
		e.preventDefault();
		await g.save();
	}
	const set = (k: keyof Form, v: string | boolean) => Object.assign(g.form!, { [k]: v });

	const around = (l: Line) => ({ from: stamp(new Date(new Date(l.time).getTime() - 3_600_000)), to: stamp(new Date(new Date(l.time).getTime() + 300_000)) });
	const columns = [
		{ key: 'time', label: 'Time' },
		{ key: 'request', label: 'Request', phone: 'detail' },
		{ key: 'status', label: 'Status', phone: 'state' },
		{ key: 'visitor', label: 'Visitor', phone: 'row' },
		{ key: 'decision', label: 'Protection', phone: 'row' },
		{ key: 'do', label: 'Details', phone: 'action' }
	];
	const logFields: (keyof Form)[] = ['request_id', 'log_mode', 'log_sample', 'log_days', 'log_address', 'log_country', 'log_show_uuids', 'log_hide'];
	const shown = (v: string | boolean) => (typeof v === 'boolean' ? (v ? 'on' : 'off') : v.replace(/\n/g, ', ') || 'none');
	const status = (l: Line) => (l.aborted ? `${l.status || ''} aborted`.trim() : String(l.status));
</script>

<ConfirmDialog bind:this={confirmDialog} />

{#snippet q(k: 'status' | 'method' | 'address' | 'id' | 'path' | 'ray' | 'query', label: string, hint: string)}
	<div class="field">
		<label for="q-{k}">{label}</label>
		<input id="q-{k}" bind:value={filter[k]} autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby={hint ? `q-${k}-hint` : undefined} />
		{#if hint}<p id="q-{k}-hint" class="hint">{hint}</p>{/if}
	</div>
{/snippet}

<div class="stack">
	{#if !ctx.service?.static}
		{const rt = $derived(ctx.runtime)}
		<Card id="load" title="CPU and memory" testid="load-card">
			{#if rt?.cpu_pct != null || rt?.mem_bytes != null}
				<p>CPU {rt.cpu_pct != null ? `${cpu(rt.cpu_pct)} of one core` : 'unknown'} · Memory {rt.mem_bytes != null ? mem(rt.mem_bytes) : 'unknown'}{rt.containers.length > 1 ? ', all containers together' : ''}</p>
			{:else}
				<p class="note"><span aria-hidden="true">◌</span> {ctx.runtimeFailed ? 'Unknown: Docker could not be asked just now.' : rt ? 'Unknown: no sample in the last minute.' : 'Reading…'}</p>
			{/if}
		</Card>
	{/if}
	<Card id="requests" title="Requests" subpage testid="requests-card">
		{#if g.guard && g.guard.settings?.log.mode === 'off'}<p class="unknown-note">This app keeps no request log. Switch it on below.</p>{/if}
		<form
			onsubmit={(e) => {
				e.preventDefault();
				void search();
			}}
		>
			<div class="filters">
				{@render q('status', 'Status', 'Such as 404, 5xx or errors.')}
				{@render q('path', 'Text in the path', '')}
				{@render q('id', 'Request ID', '')}
				{#if result ? result.addresses : isAdmin()}{@render q('address', 'Visitor address or range', '')}{/if}
			</div>
			<details class="more">
				<summary>More filters</summary>
				<div class="filters">
					{@render q('method', 'Method', '')}
					<div class="field">
						<label for="q-decision">What the protection did</label>
						<select id="q-decision" bind:value={filter.decision}>
							<option value="">Anything</option>
							{#each DECISIONS as d (d)}<option value={d}>{reasonWord(d)}</option>{/each}
						</select>
					</div>
					{@render q('ray', 'Cloudflare Ray ID', '')}
					{@render q('query', 'Anywhere in the line', 'Plain text, or a pattern when "Plain text" is off.')}
					<div class="field"><label for="q-from">From (UTC)</label><input id="q-from" type="datetime-local" bind:value={filter.from} /></div>
					<div class="field"><label for="q-to">To (UTC)</label><input id="q-to" type="datetime-local" bind:value={filter.to} /></div>
				</div>
				<label class="chk"><input type="checkbox" bind:checked={filter.literal} /> Plain text</label>
				<label class="chk"><input type="checkbox" bind:checked={filter.match_case} /> Match case</label>
			</details>
			<p class="actions">
				<button type="submit" class="primary" aria-disabled={searching ? 'true' : undefined}>Search requests</button>
			</p>
		</form>
		<ActionRow name="Trace one request">
			Shows everything kept about the ID typed in Request ID.
			{#snippet action()}<button type="button" onclick={traceTyped}>Trace this request ID</button>{/snippet}
		</ActionRow>

		{#if result}
			<div data-testid="search-info">
				{#if result.note}<p>{visible(result.note)}</p>{/if}
				<p class="small">
					{#if result.oldest}The log goes back to {absolute(result.oldest)}. {/if}
					{#if result.limited_lines || result.disk_lines}Not written since the server started: {result.limited_lines} lines over the limit a second, {result.disk_lines} because the disk was slow or full. {/if}
					{#if !result.addresses}Visitor addresses are not shown to you.{/if}
				</p>
			</div>
			<ResponsiveTable caption="Requests, newest first" hideCaption cardsWhenTight {columns} rows={lines} rowKey={(l: Line) => l.row!} rowLabel={(l: Line) => visible(`${l.method} ${l.path}`)} empty="No requests match.">
				{#snippet phone(l: Line)}
					<Row facts={[absolute(l.time), `${visible(l.address ?? 'address not shown')}${l.country ? ` ${visible(l.country)}` : ''}`, l.via, l.decision && reasonWord(l.decision)]}>
						{#snippet name()}<button type="button" onclick={() => open(l, l.id)}>{visible(l.method)} {visible(l.path)}<span class="sr">: details</span></button>{/snippet}
						{#snippet badge()}<span>{status(l)}</span>{/snippet}
					</Row>
				{/snippet}
				{#snippet cell(l: Line, key: string)}
					{#if key === 'time'}{absolute(l.time)}
					{:else if key === 'request'}{visible(l.method)} <Cut text={l.path} max={60} what="path" />
					{:else if key === 'status'}{status(l)}
					{:else if key === 'visitor'}<bdi class="long">{visible(l.address ?? 'not shown')}</bdi>{l.country ? ` ${visible(l.country)}` : ''} <span class="small">{l.via}</span>
					{:else if key === 'decision'}{l.decision ? reasonWord(l.decision) : '—'}
					{:else}<button type="button" class="word" onclick={() => open(l, l.id)}>Details<span class="sr"> of {visible(l.method)} at {absolute(l.time)}</span></button>{/if}
				{/snippet}
			</ResponsiveTable>
			{#if result.cursor && !result.done}<p class="actions"><button type="button" onclick={() => search(result!.cursor)} aria-disabled={searching ? 'true' : undefined}>Read older lines</button></p>{/if}
			{#if lines.some((l) => l.country)}<p class="small">Country data by <a href="https://db-ip.com" target="_blank" rel="noopener noreferrer">DB-IP.com</a> (opens db-ip.com).</p>{/if}
		{/if}
		<p class="small">
			Visitor addresses are personal data. {#if g.base}They are kept at most {g.base.log_days} days, and busy apps keep less.{:else}How long they are kept could not be loaded.{/if} Query strings, other headers, cookies and bodies are never written. Secrets in paths are hidden, but a short code, or a token made of words, can still get in.
		</p>
	</Card>

	{#if g.guard && g.form}
		<Card id="log-settings" title="Request log and ID settings">
			{#if !canEdit}
				<p class="small">Only an administrator can change these.</p>
				<dl class="kv wide">{#each logFields as k (k)}<dt>{FIELD_LABELS[k]}</dt><dd>{shown(g.form[k])}</dd>{/each}</dl>
			{:else}
				<form onsubmit={saveLog} novalidate>
					{#if g.changes.length}
						<div class="unknown-note" data-testid="settings-changes">
							<p>Changed by somebody else:</p>
							<ul>{#each g.changes as c, i (i)}<li>{c}</li>{/each}</ul>
						</div>
					{/if}
					<div class="field">
						<label for="g-request_id">Request ID</label>
						<select id="g-request_id" value={g.form.request_id} onchange={(e) => set('request_id', e.currentTarget.value)}>
							<option value="off">Off</option>
							<option value="separate">Own header, X-ServerDock-Request-Id</option>
							<option value="replace">Replace X-Request-Id</option>
						</select>
					</div>
					{#if g.form.request_id === 'replace'}<p class="unknown-note">Some webhook senders sign X-Request-Id (Mercado Pago, for one): replacing it breaks their signature.</p>{/if}
					<div class="field">
						<label for="g-log_mode">Request log</label>
						<select id="g-log_mode" value={g.form.log_mode} onchange={(e) => set('log_mode', e.currentTarget.value)}>
							<option value="off">Off</option>
							<option value="errors">Errors only</option>
							<option value="all">All requests</option>
						</select>
					</div>
					{#if g.form.log_mode !== 'off'}
						<div class="field"><label for="g-log_sample">Keep 1 in N successful requests</label><input id="g-log_sample" inputmode="numeric" value={g.form.log_sample} oninput={(e) => set('log_sample', e.currentTarget.value)} aria-invalid={g.bad?.field === 'log_sample' ? 'true' : undefined} aria-describedby={g.bad?.field === 'log_sample' ? 'g-log_sample-error' : undefined} />{#if g.bad?.field === 'log_sample'}<p id="g-log_sample-error" class="error">{g.bad.error}</p>{/if}</div>
						<div class="field"><label for="g-log_days">Days kept (1 to 30)</label><input id="g-log_days" inputmode="numeric" value={g.form.log_days} oninput={(e) => set('log_days', e.currentTarget.value)} aria-invalid={g.bad?.field === 'log_days' ? 'true' : undefined} aria-describedby={g.bad?.field === 'log_days' ? 'g-log_days-error' : undefined} />{#if g.bad?.field === 'log_days'}<p id="g-log_days-error" class="error">{g.bad.error}</p>{/if}</div>
						<div class="field">
							<label for="g-log_address">Visitor addresses</label>
							<select id="g-log_address" value={g.form.log_address} onchange={(e) => set('log_address', e.currentTarget.value)} aria-describedby="g-log_address-hint">
								<option value="full">Full</option>
								<option value="short">Shortened (/24, /48)</option>
								<option value="none">None</option>
							</select>
							<p id="g-log_address-hint" class="hint">Addresses are personal data: you may have to tell your visitors. Members and API tokens see them only if switched on under ShieldDock.</p>
						</div>
						<label class="chk"><input type="checkbox" checked={g.form.log_country} onchange={(e) => set('log_country', e.currentTarget.checked)} /> Write the country</label>
						<label class="chk"><input type="checkbox" checked={g.form.log_show_uuids} onchange={(e) => set('log_show_uuids', e.currentTarget.checked)} /> Show UUIDs in paths</label>
						<div class="field"><label for="g-log_hide">Hide everything after these prefixes</label><textarea id="g-log_hide" rows="2" value={g.form.log_hide} oninput={(e) => set('log_hide', e.currentTarget.value)} autocapitalize="none" spellcheck="false" aria-invalid={g.bad?.field === 'log_hide' ? 'true' : undefined} aria-describedby={g.bad?.field === 'log_hide' ? 'g-log_hide-error' : undefined}></textarea>{#if g.bad?.field === 'log_hide'}<p id="g-log_hide-error" class="error">{g.bad.error}</p>{/if}</div>
					{/if}
					{#if consoleOff(g.guard.status)}<p class="unknown-note">{OFF_SENTENCE} Saving switches it on again.</p>{/if}
					<p class="actions"><button type="submit" aria-disabled={g.busy ? 'true' : undefined}>Save log settings</button></p>
				</form>
			{/if}
		</Card>
		<GuardRules bind:this={rules} service={ref} guard={g.guard} canEdit={can('guard.rules_set')} listed={false} reload={async () => void (await g.load())} onsaved={g.saved} onfail={(m) => void ctx.alert(m)} />
	{/if}
</div>

<Dialog bind:this={detail} title={line ? 'Request' : 'Trace'} wide headingFirst>
	{#if line}
		<dl class="kv wide" data-testid="request-detail">
			<dt>Time</dt><dd>{absolute(line.time)}</dd>
			<dt>Request ID</dt><dd><code>{line.id}</code></dd>
			<dt>Request</dt><dd>{visible(line.method)} <Cut text={line.path} max={200} what="path" /></dd>
			<dt>Domain</dt><dd>{visible(line.domain ?? '') || (line.port ? `port ${line.port}` : 'none')}</dd>
			<dt>Status</dt><dd>{status(line)}</dd>
			<dt>Took</dt><dd>{line.duration_ms} ms, {line.bytes} bytes</dd>
			<dt>Visitor</dt><dd><bdi>{visible(line.address ?? 'not shown')}</bdi> ({line.via})</dd>
			{#if line.country}<dt>Country</dt><dd>{line.country} (<a href="https://db-ip.com" target="_blank" rel="noopener noreferrer">DB-IP.com</a>, opens db-ip.com)</dd>{/if}
			{#if line.country_from_cloudflare}<dt>Country, from Cloudflare</dt><dd>{visible(line.country_from_cloudflare)}</dd>{/if}
			{#if line.ray}<dt>Ray ID</dt><dd><code>{line.ray}</code></dd>{/if}
			<dt>Protection</dt><dd>{line.decision ? visible(`${reasonWord(line.decision)}${line.rule ? ` (rule ${line.rule})` : ''}`) : 'Let through'}</dd>
			{#if line.user_agent}<dt>User agent</dt><dd><Cut text={line.user_agent} max={100} what="user agent" /></dd>{/if}
		</dl>
		<div class="actions">
			<button type="button" onclick={() => follow(line!.id)} aria-disabled={tracing ? 'true' : undefined}>Trace</button>
			{#if can('guard.rules_set') && g.guard}
				{#if line.address}<button type="button" onclick={() => block('address')}>Block this address…</button>{/if}
				{#if line.country || line.country_from_cloudflare}<button type="button" onclick={() => block('country')}>Block this country…</button>{/if}
			{/if}
		</div>
	{/if}
	<div data-testid="trace">
		<p id="trace-out" role="status" tabindex="-1" class={{ error: !!traceError }}>{tracing ? 'Following the request…' : traceError || (trace ? `Trace ready: ${trace.output.length} ${trace.output.length === 1 ? 'line' : 'lines'} of output.` : '')}</p>
		{#if trace}
			<h3>Trace of {trace.id}</h3>
			<p>Came in at {absolute(trace.at)}.</p>
			{#each trace.notes as n, i (i)}<p class="long">{visible(n)}</p>{/each}
			{#if trace.output.length}
				<ul class="out" role="list">{#each trace.output as o, i (i)}<li><strong>{o.service}</strong>{o.source ? ` (${visible(o.source)})` : ''}: <Cut text={o.line} max={300} what="line" /></li>{/each}</ul>
			{/if}
		{/if}
	</div>
	{#if line && isAdmin()}
		<h3>Look up at Cloudflare</h3>
		{#if !zones.length}<p>No zone is set up: <a href="/shield/cloudflare">add one under ShieldDock</a>.</p>
		{:else if line.ray}<CfLookup {zones} kind="ray" value={line.ray} {...around(line)} />
		{:else if line.address}<CfLookup {zones} kind="address" value={line.address} {...around(line)} />
		{:else}<p>This line has no Ray ID and no address to look up.</p>{/if}
	{/if}
	<div class="actions"><button type="button" onclick={() => detail?.close()}>Close</button></div>
</Dialog>

<style>
	.filters {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(14rem, 100%), 1fr));
		gap: 0 1rem;
		align-items: start;
	}
	.chk {
		display: flex;
	}
	.word {
		white-space: nowrap;
		overflow-wrap: normal;
	}
	.long,
	dd {
		overflow-wrap: anywhere;
	}
	h3 {
		margin: 1rem 0 0.5rem;
		font-size: 1rem;
	}
	.out {
		padding: 0;
		list-style: none;
		font-family: var(--mono);
		font-size: 0.875rem;
		overflow-wrap: anywhere;
	}
	textarea {
		display: block;
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
</style>
