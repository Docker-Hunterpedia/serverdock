<script lang="ts">
	// Uptime checks (plan 0063, D2): addresses asked from a server, their state, a day of answer times, 90 days and the
	// outages. Unknown is said as unknown.
	import { onDestroy, onMount, tick } from 'svelte';
	import { page } from '$app/state';
	import Alerts from '../../../lib/Alerts.svelte';
	import Bars from '../../../lib/Bars.svelte';
	import Card from '../../../lib/Card.svelte';
	import ConfirmDialog from '../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../lib/Dialog.svelte';
	import Field from '../../../lib/Field.svelte';
	import GuideLink from '../../../lib/GuideLink.svelte';
	import MenuButton from '../../../lib/MenuButton.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import UptimeState from '../../../lib/UptimeState.svelte';
	import { ApiError, runAction } from '../../../lib/api';
	import { isAdmin } from '../../../lib/me.svelte';
	import { listServers, type ServerRow } from '../../../lib/servers';
	import { loadErrorMessage, mutationMessage } from '../../../lib/services';
	import { docUrl } from '../../../lib/site';
	import { absolute } from '../../../lib/time';
	import { EVERY, getCheck, listChecks, serverWord, share, stateWord, type Check, type Detail } from '../../../lib/uptime';

	let checks: Check[] | undefined = $state();
	let failing: string[] = $state([]);
	let servers: ServerRow[] = $state([]);
	let projects: string[] = $state([]);
	let detail: Detail | undefined = $state();
	let loadError: string | null = $state(null);
	let actError: string | null = $state(null);
	let status = $state('Loading the checks…');
	let ctrl: AbortController | undefined;
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let dialog: Dialog | undefined = $state();
	let detailBox: HTMLElement | undefined = $state();

	const remote = $derived(servers.filter((s) => s.kind !== 'local'));
	const down = $derived((checks ?? []).filter((c) => c.state === 'down' && !c.paused));

	async function load(said = '') {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await listChecks(c.signal);
			if (c !== ctrl) return;
			checks = out.checks ?? [];
			failing = out.servers_failing ?? [];
			loadError = null;
			status = said;
			const at = checks.find((x) => x.name === detail?.check.name)?.name ?? checks[0]?.name;
			detail = at ? await getCheck(at, c.signal) : undefined;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				loadError = msg;
				status = '';
			}
		}
	}
	/** The servers and projects of the form: without them the form still works, with this server only. */
	async function loadChoices() {
		if (!isAdmin()) return;
		try {
			servers = (await listServers()).servers ?? [];
			projects = ((await runAction<{ projects: { name: string }[] }>('projects.list')).projects ?? []).map((p) => p.name);
		} catch (e) {
			await loadErrorMessage(e);
		}
	}
	onMount(async () => {
		void loadChoices();
		await load();
		const add = page.url.searchParams.get('add');
		if (add && isAdmin()) edit(undefined, add);
	});
	onDestroy(() => ctrl?.abort());

	async function show(name: string) {
		try {
			detail = await getCheck(name);
		} catch (e) {
			actError = (await loadErrorMessage(e)) ?? null;
			return;
		}
		await tick();
		const h = detailBox?.querySelector<HTMLElement>('h2');
		h?.focus();
		h?.scrollIntoView({ block: 'start' });
	}

	const blank = { name: '', kind: 'http', address: '', expected: '200-399', word: '', interval: '60', server: '', project: '', private: false };
	let form = $state({ ...blank });
	let editing = $state('');
	let errors = $state({ name: '', address: '' });
	let formError = $state('');
	let tested = $state('');
	let busy = $state(false);
	let serverChosen = false;

	/** A connected server that does not run the app sees its outage; without one, this server asks. */
	const suggested = () => remote.find((s) => s.status === 'connected')?.name ?? '';

	function edit(c?: Check, address = '') {
		editing = c?.name ?? '';
		serverChosen = !!c;
		form = c
			? { name: c.name, kind: c.kind, address: c.address ?? '', expected: c.expected ?? '200-399', word: c.word ?? '', interval: String(c.interval_s), server: c.server ?? '', project: c.project ?? '', private: !!c.allow_private }
			: { ...blank, address, server: suggested() };
		errors = { name: '', address: '' };
		formError = tested = '';
		dialog?.open();
	}

	const input = () => ({
		name: form.name.trim(),
		kind: form.kind,
		address: form.address.trim(),
		...(form.kind === 'http' ? { expected: form.expected.trim(), word: form.word } : {}),
		interval_s: Number(form.interval),
		server: serverChosen || editing ? form.server : form.server || suggested(),
		project: form.project,
		allow_private: form.private
	});

	async function valid(): Promise<boolean> {
		errors.name = form.name.trim() ? '' : 'Give the check a name.';
		const a = form.address.trim();
		errors.address =
			form.kind === 'http' ? (/^https?:\/\/[^\s/]+/i.test(a) ? '' : 'Enter an address that starts with https:// or http://') : /^[^\s/]+:\d{1,5}$/.test(a) ? '' : 'Enter a name and a port, such as db1.example.com:5432';
		if (!errors.name && !errors.address) return true;
		await tick();
		document.getElementById(errors.name ? 'c-name' : 'c-address')?.focus();
		return false;
	}

	const why = (e: unknown) => {
		if (!(e instanceof ApiError)) throw e;
		return mutationMessage(e);
	};

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !(await valid())) return;
		busy = true;
		formError = '';
		try {
			const out = editing ? await runAction<{ name: string; note?: string }>('uptime.update', { check: editing, ...input() }) : await runAction<{ name: string; note?: string }>('uptime.create', input());
			dialog?.close();
			await load(`${editing ? 'Saved' : 'Added'} “${out.name}”. ${out.note ?? (editing ? '' : 'Its state is unknown until the first answer.')}`);
			alerts?.focusStatus();
		} catch (err) {
			formError = why(err);
		} finally {
			busy = false;
		}
	}

	async function test() {
		if (busy || !(await valid())) return;
		busy = true;
		tested = 'Asking…';
		formError = '';
		try {
			const r = await runAction<{ ok: boolean; reason_text?: string; ms: number; status?: number }>('uptime.test', input());
			tested = r.ok ? `It answers: ${r.status ? `status ${r.status}, ` : ''}${r.ms} ms. Nothing was saved.` : `Not good: ${r.reason_text}${r.status ? ` (status ${r.status})` : ''}. Nothing was saved.`;
		} catch (err) {
			tested = '';
			formError = why(err);
		} finally {
			busy = false;
		}
	}

	async function act(name: string, what: 'pause' | 'resume' | 'remove') {
		if (what === 'remove') {
			const ok = await confirm?.ask({
				title: `Remove the check “${name}”?`,
				lines: ['The check and its 90 days of history are deleted. It is also taken off every status page.'],
				confirm: `Remove “${name}”`,
				danger: true
			});
			if (!ok) return;
		}
		actError = null;
		try {
			await runAction(`uptime.${what}`, { name }, undefined, what === 'remove' ? name : undefined);
			await load(what === 'remove' ? `Removed “${name}”.` : what === 'pause' ? `Paused “${name}”. Nothing is asked and no alert is sent.` : `“${name}” is asked again. Unknown until it answers.`);
			alerts?.focusStatus();
		} catch (err) {
			actError = why(err);
		}
	}

	// A day of answer times, one point per half hour. A gap is where nothing answered.
	const line = $derived.by(() => {
		const slots = detail?.slots ?? [];
		const ms = slots.map((s) => s.ms_avg ?? null);
		const known = ms.filter((v): v is number => v != null);
		if (!known.length) return null;
		const top = Math.max(...known) * 1.15 || 1;
		let pen = false;
		let path = '';
		ms.forEach((v, i) => {
			if (v == null) {
				pen = false;
				return;
			}
			const x = ((i / 47) * 600).toFixed(1);
			const y = (120 - (v / top) * 115).toFixed(1);
			path += pen ? `L${x} ${y}` : `M${x} ${y}h0.1`;
			pen = true;
		});
		return { path, usual: Math.round(known.reduce((a, b) => a + b, 0) / known.length), slowest: Math.max(...slots.map((s) => s.ms_max ?? 0)) };
	});

	const lasted = (s: number) => (s < 60 ? `${s} s` : s < 3600 ? `${Math.floor(s / 60)} min` : `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`);
</script>

<svelte:head>
	<title>Uptime · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">Infrastructure</p>
		<PageHeading>Uptime checks</PageHeading>
		<p class="sub">ServerDock asks your sites if they are there, and tells you when they are not.</p>
	</div>
	<div class="actions">
		<GuideLink href={docUrl('guides/uptime-checks/')} about="uptime checks" />
		<button type="button" onclick={() => load('Updated.')}>Refresh</button>
		{#if isAdmin()}<button type="button" class="primary" onclick={() => edit()}>Add check…</button>{/if}
	</div>
</div>

<Alerts error={actError ?? (loadError ? `Status unknown: could not load the checks. ${loadError}` : null)} {status} bind:this={alerts} />

<p class="note"><StatusIcon name="info" /> If this server is down, ServerDock cannot tell you: it is the one that sends the alerts. Use an outside service to watch the panel’s address.</p>
{#if isAdmin() && !remote.length}
	<p class="note">This server checks itself. It does not see when its own network is down. A server that asks its own address does not pass the provider’s firewall, so “Up” does not prove that visitors get through. <a href="/servers">Add a server</a></p>
{/if}
{#each failing as s (s)}
	<p class="bad"><StatusIcon name="error" /> <b>All checks from {serverWord(s)} fail.</b> The addresses are down, or {serverWord(s)} has lost its network.</p>
{/each}

{#if loadError}
	<p><button type="button" onclick={() => load()}>Try again</button></p>
{:else if checks === undefined}
	<p class="note">Loading the checks…</p>
{:else}
	{#if down.length}
		<p class="bad"><StatusIcon name="error" /> <b>{down.map((c) => c.name).join(', ')} {down.length === 1 ? 'is' : 'are'} down.</b> <button type="button" class="link" onclick={() => show(down[0].name)}>See what happened</button></p>
	{/if}
	<Card id="checks" title="Checks" landmark={false}>
		<ResponsiveTable
			caption="Uptime checks"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'name', label: 'Check' },
				{ key: 'state', label: 'State' },
				{ key: 'ms', label: 'Answer time' },
				{ key: 'days', label: 'Last 90 days' },
				{ key: 'cert', label: 'Certificate' },
				...(isAdmin() ? [{ key: 'act', label: 'Actions' }] : [])
			]}
			rows={checks}
			rowKey={(c) => c.name}
			rowLabel={(c) => c.name}
			empty="No check yet. Add one to be told when a site stops answering."
		>
			{#snippet cell(c, key)}
				{#if key === 'name'}
					<button type="button" class="link name" aria-pressed={detail?.check.name === c.name} onclick={() => show(c.name)}>{c.name}</button>
					<span class="small brk">{c.kind === 'tcp' ? 'TCP' : 'HTTP'} · {c.address || 'Address unknown'}</span>
					{#if c.domain_removed}<span class="small"><StatusIcon name="warn" /> This domain was removed</span>{/if}
				{:else if key === 'state'}<UptimeState check={c} />{#if stateWord(c) === 'Unknown' && c.reason_text}<span class="small">{c.reason_text}</span>{/if}
				{:else if key === 'ms'}{c.ms == null ? 'Unknown' : `${c.ms} ms`}
				{:else if key === 'days'}<Bars bars={c.bars} label={c.name} /><span class="small">{share(c.uptime_90d)}</span>
				{:else if key === 'cert'}
					{#if c.certificate_days == null}{c.kind === 'tcp' || c.address?.startsWith('http:') ? 'None' : 'Unknown'}
					{:else if c.certificate_days <= 14}<span class="nw"><StatusIcon name="warn" /> {c.certificate_days} days left</span>
					{:else}<span class="nw">{c.certificate_days} days left</span>{/if}
				{:else}
					<MenuButton
						compact
						label="Actions for {c.name}"
						items={[
							{ label: 'Edit', onpick: () => edit(c) },
							{ label: c.paused ? 'Resume' : 'Pause', onpick: () => act(c.name, c.paused ? 'resume' : 'pause') },
							'separator',
							{ label: 'Remove', danger: true, onpick: () => act(c.name, 'remove') }
						]}
					/>
				{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>

	{#if detail}
		{const c = $derived(detail.check)}
		<div class="detail" bind:this={detailBox}>
			<Card id="detail" title={c.name} landmark={false} subpage>
				{#snippet actions()}<UptimeState check={c} />{/snippet}
				<p class="note">
					Asked every {EVERY[c.interval_s]} from {serverWord(c.server)}. Down after 3 failures in a row; up again after 2 good answers.
					{#if c.service}The address belongs to <a href="/services/{c.service}">{c.service}</a>.{/if}
					{#if c.reason_text}<b>{c.reason_text}.</b>{/if}
				</p>
				<h3>Answer time, last 24 hours</h3>
				{#if line}
					<svg viewBox="0 0 600 120" preserveAspectRatio="none" role="img" aria-label="Answer time over 24 hours: on average {line.usual} ms, slowest {line.slowest} ms">
						<path class="grid" d="M0 119.5H600M0 60H600" />
						<path class="line" d={line.path} />
					</svg>
					<p class="small">On average {line.usual} ms, slowest {line.slowest} ms. A gap is a time without a good answer.</p>
				{:else}
					<p class="note">No answers to draw{c.paused ? ': this check is paused.' : ' yet.'}</p>
				{/if}
				<h3>Outages</h3>
				{#if isAdmin() && detail.outages?.length}<p><a href="/status-pages?incident={encodeURIComponent(c.name)}">Write an incident about {c.name}</a></p>{/if}
				{#if detail.outages?.length}
					<ul class="inc" role="list">
						{#each detail.outages as o (o.started)}
							<li>
								<StatusIcon name={o.ended ? 'ok' : 'error'} />
								<span><b>{o.ended ? absolute(o.started) : `Not ended, since ${absolute(o.started)}`}</b> · {lasted(o.seconds)}<span class="small">{o.reason_text}</span></span>
							</li>
						{/each}
					</ul>
				{:else}
					<p class="note">None recorded.</p>
				{/if}
			</Card>
		</div>
	{/if}
{/if}

<ConfirmDialog bind:this={confirm} />

<Dialog bind:this={dialog} title={editing ? 'Edit check' : 'Add check'}>
	<form onsubmit={save} novalidate>
		<Field id="c-name" label="Name" bind:value={form.name} error={errors.name} maxlength={60} />
		<div class="field">
			<label for="c-kind">Kind</label>
			<select id="c-kind" bind:value={form.kind}><option value="http">HTTP: a web page or API</option><option value="tcp">TCP: a port is open</option></select>
		</div>
		<Field id="c-address" label="Address" bind:value={form.address} error={errors.address} hint={form.kind === 'http' ? 'For example https://shop.example.com. No user name or password.' : 'For example db1.example.com:5432'} />
		{#if form.kind === 'http'}
			<Field id="c-status" label="Expected status" bind:value={form.expected} hint="A number such as 200, or a range such as 200-399." />
			<Field id="c-word" label="A word on the page (optional)" bind:value={form.word} hint="The check fails if the page does not contain it." maxlength={200} />
		{/if}
		<div class="field">
			<label for="c-every">Every</label>
			<select id="c-every" bind:value={form.interval}>
				{#each Object.entries(EVERY) as [v, w] (v)}<option value={v}>{w === 'minute' ? '1 minute' : w}</option>{/each}
			</select>
		</div>
		<div class="field">
			<label for="c-from">Check from</label>
			<select id="c-from" bind:value={form.server} onchange={() => (serverChosen = true)} aria-describedby="c-from-hint">
				<option value="">This server</option>
				{#each remote as s (s.name)}<option value={s.name}>{s.name}</option>{/each}
			</select>
			<p class="hint" id="c-from-hint">Choose a server that does not run the site, so an outage there is still seen.</p>
		</div>
		<div class="field">
			<label for="c-project">Project (optional)</label>
			<select id="c-project" bind:value={form.project}>
				<option value="">None</option>
				{#each projects as p (p)}<option value={p}>{p}</option>{/each}
			</select>
		</div>
		<label class="chk"><input type="checkbox" bind:checked={form.private} /> <span>Also ask private network addresses (10.x, 192.168.x and the like)</span></label>
		<p role="status" class="said">{tested}</p>
		{#if formError}<p class="error" role="alert">{formError}</p>{/if}
		<div class="actions end">
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
			<button type="button" onclick={test} aria-disabled={busy ? 'true' : undefined}>Test now</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{editing ? 'Save check' : 'Add check'}</button>
		</div>
	</form>
</Dialog>

<style>
	.bad {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--red);
		border-radius: 0.75rem;
	}
	button.name {
		display: block;
		padding-inline: 0;
		font-weight: 600;
		text-align: left;
	}
	.small {
		display: block;
	}
	.detail {
		margin-top: 1.125rem;
	}
	h3 {
		margin: 1rem 0 0.5rem;
		font-size: 0.875rem;
	}
	svg {
		display: block;
		width: 100%;
		height: 7.5rem;
	}
	path {
		fill: none;
		vector-effect: non-scaling-stroke;
	}
	.grid {
		stroke: var(--line-2);
	}
	.line {
		stroke: var(--accent-mark);
		stroke-width: 2;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.inc {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.inc li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr);
		gap: 0.625rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.inc li:last-child {
		border-bottom: 0;
	}
	.end {
		justify-content: flex-end;
	}
	.said:empty {
		margin: 0;
	}
</style>
