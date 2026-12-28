<script lang="ts">
	// PREVIEW (phase 3, D2): HTTP and TCP checks run from another server.
	import { tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import MenuButton from '../../../../../lib/MenuButton.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import Bars from '../../../../../lib/preview/fleet/Bars.svelte';
	import { days } from '../../../../../lib/preview/fleet/days';
	import { seen, uptime, type Check } from '../../../../../lib/preview/fleet/uptime.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';

	const rows = $derived(uptime.checks.map(seen));
	let at = $state('shop');
	const current = $derived(rows.find((c) => c.id === at) ?? rows[0]);
	const down = $derived(rows.filter((c) => c.state === 'Down'));
	let said = $state('');

	let detailCard: HTMLElement | undefined = $state();
	async function show(id: string) {
		at = id;
		await tick();
		const h = detailCard?.querySelector<HTMLElement>('h2');
		h?.focus();
		h?.scrollIntoView({ block: 'start' });
	}

	let dialog: Dialog | undefined = $state();
	let editing = $state('');
	const blank = { name: '', kind: 'HTTP' as Check['kind'], address: '', status: '200', word: '', every: '60', fails: '3', oks: '2', from: 'web1' };
	let form = $state({ ...blank });
	let errors = $state({ name: '', address: '' });
	function edit(id = '') {
		const c = uptime.checks.find((x) => x.id === id);
		editing = id;
		form = c ? { name: c.name, kind: c.kind, address: c.address, status: c.status, word: c.word, every: String(c.every), fails: String(c.fails), oks: String(c.oks), from: c.from } : { ...blank };
		errors = { name: '', address: '' };
		dialog?.open();
	}
	async function save(e: SubmitEvent) {
		e.preventDefault();
		errors.name = form.name.trim() ? '' : 'Give the check a name.';
		errors.address = form.kind === 'HTTP' ? (/^https?:\/\/\S+\.\S+/.test(form.address.trim()) ? '' : 'Enter an address that starts with https://') : /^[^\s/]+:\d{1,5}$/.test(form.address.trim()) ? '' : 'Enter a name and a port, such as db1.example.com:5432';
		if (errors.name || errors.address) {
			await tick();
			document.getElementById(errors.name ? 'c-name' : 'c-address')?.focus();
			return;
		}
		const set = { name: form.name.trim(), kind: form.kind, address: form.address.trim(), status: form.status, word: form.word, every: Number(form.every) || 60, fails: Number(form.fails) || 3, oks: Number(form.oks) || 2, from: form.from };
		const c = uptime.checks.find((x) => x.id === editing);
		if (c) Object.assign(c, set);
		else uptime.checks.push({ ...set, id: `c${uptime.checks.length}`, state: 'Unknown', ms: null, cert: null, days: days([], [], 0), incidents: [] });
		said = c ? `Saved “${set.name}”.` : `Added “${set.name}”. Its state is unknown until the first answer.`;
		dialog?.close();
	}
	function pause(id: string) {
		const c = uptime.checks.find((x) => x.id === id)!;
		c.state = c.state === 'Paused' ? 'Unknown' : 'Paused';
		c.ms = null;
		said = c.state === 'Paused' ? `Paused “${c.name}”. Nothing is checked and no alert is sent.` : `“${c.name}” is checked again. Unknown until it answers.`;
	}
	function remove(id: string) {
		said = `Removed “${uptime.checks.find((x) => x.id === id)!.name}”.`;
		uptime.checks = uptime.checks.filter((x) => x.id !== id);
	}

	// The answer times of one day, one point per half hour. A gap is where nothing answered.
	const line = $derived.by(() => {
		if (current?.ms == null && current?.state !== 'Down') return null;
		const usual = current.ms ?? 182;
		const pts = Array.from({ length: 48 }, (_, i) => Math.round(usual * (1 + 0.18 * Math.sin(i * 1.7) + 0.12 * Math.sin(i * 0.55) + (i === 31 ? 1.3 : 0))));
		const top = Math.max(...pts) * 1.15;
		const shown = current.state === 'Down' ? pts.slice(0, 47) : pts;
		return { usual, slowest: Math.max(...shown), path: shown.map((v, i) => `${i ? 'L' : 'M'}${((i / 47) * 600).toFixed(1)} ${(120 - (v / top) * 120).toFixed(1)}`).join(' ') };
	});
	const ICON = { Up: 'ok', Down: 'error' } as const;
</script>

{#snippet state(c: Check)}
	{#if c.state === 'Up' || c.state === 'Down'}<Badge icon={ICON[c.state]} word={c.state} tone={c.state === 'Down' ? 'strong' : 'normal'} />
	{:else}<Badge symbol={c.state === 'Paused' ? '‖' : '?'} word={c.state} tone="dashed" />{/if}
{/snippet}

{#if uptime.single}
	<p class="unknown-note"><StatusIcon name="info" /> <b>You have one server, so it checks itself.</b> If the whole server stops, it cannot see that and cannot tell you. Add a second server, or use an outside service, to be told. <a href="/servers">Add a server</a></p>
{/if}
{#if down.length}
	<p class="alert"><StatusIcon name="error" /> <b>{down.map((c) => c.name).join(', ')} is down.</b> Seen from {down[0].from}. <button type="button" class="link" onclick={() => show(down[0].id)}>See what happened</button></p>
{/if}
<p class="said" role="status">{said}</p>

<Card id="checks" title="Checks" landmark={false}>
	{#snippet actions()}<button type="button" class="primary" onclick={() => edit()}>Add check</button>{/snippet}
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
			{ key: 'act', label: 'Actions' }
		]}
		{rows}
		rowKey={(c) => c.id}
		rowLabel={(c) => c.name}
		empty="No check yet. Add one to be told when a site stops answering."
	>
		{#snippet cell(c, key)}
			{#if key === 'name'}
				<button type="button" class="link name" aria-pressed={current?.id === c.id} onclick={() => show(c.id)}>{c.name}</button>
				<span class="small brk addr">{c.kind} · {c.address}</span>
			{:else if key === 'state'}{@render state(c)}
			{:else if key === 'ms'}{c.ms == null ? 'Unknown' : `${c.ms} ms`}
			{:else if key === 'days'}<Bars days={c.days} label={c.name} />
			{:else if key === 'cert'}
				{#if c.cert == null}{c.kind === 'TCP' ? 'None' : 'Unknown'}
				{:else if c.cert <= 14}<span class="nw"><StatusIcon name="warn" /> {c.cert} days left</span>
				{:else}<span class="nw">{c.cert} days left</span>{/if}
			{:else}
				<MenuButton compact label="Actions for {c.name}" items={[{ label: 'Edit', onpick: () => edit(c.id) }, { label: c.state === 'Paused' ? 'Resume' : 'Pause', onpick: () => pause(c.id) }, 'separator', { label: 'Remove', danger: true, onpick: () => remove(c.id) }]} />
			{/if}
		{/snippet}
	</ResponsiveTable>
</Card>

{#if current}
	<div class="detail" bind:this={detailCard}>
		<Card id="detail" title={current.name} landmark={false} subpage>
			{#snippet actions()}{@render state(current)}{/snippet}
			<p class="note">{current.kind === 'HTTP' ? `Expects status ${current.status}${current.word ? ` and the words “${current.word}”` : ''}.` : 'Expects the port to open.'} Checked every {current.every} seconds from {current.from}. Alerts after {current.fails} failures in a row; “back” after {current.oks} successes.</p>
			<h3>Answer time, last 24 hours</h3>
			{#if line}
				<svg viewBox="0 0 600 120" preserveAspectRatio="none" role="img" aria-label="Answer time over 24 hours: usually about {line.usual} ms, slowest {line.slowest} ms{current.state === 'Down' ? ', no answer now' : ''}">
					<path class="grid" d="M0 119.5H600M0 60H600" />
					<path class="line" d={line.path} />
				</svg>
				<p class="small">Usually about {line.usual} ms, slowest {line.slowest} ms.{current.state === 'Down' ? ' The line stops where answers stopped.' : ''}</p>
			{:else}
				<p class="unknown-note">No answers to draw{current.state === 'Paused' ? ': this check is paused.' : ' yet.'}</p>
			{/if}
			<h3>Incidents</h3>
			{#if current.incidents.length}
				<ul class="inc" role="list">
					{#each current.incidents as i (i.when)}
						<li><StatusIcon name={i.when === 'Now' && preview.fail ? 'error' : 'ok'} /><span><b>{i.when === 'Now' ? 'Down now' : i.when}</b> · {i.lasted}<span class="small">{i.what}</span></span></li>
					{/each}
				</ul>
			{:else}
				<p class="note">None recorded.</p>
			{/if}
		</Card>
	</div>
{/if}

<Dialog bind:this={dialog} title={editing ? 'Edit check' : 'Add check'}>
	<form onsubmit={save} novalidate>
		<Field id="c-name" label="Name" bind:value={form.name} error={errors.name} />
		<div class="field"><label for="c-kind">Kind</label><select id="c-kind" bind:value={form.kind}><option value="HTTP">HTTP: a web page or API</option><option value="TCP">TCP: a port is open</option></select></div>
		<Field id="c-address" label="Address" bind:value={form.address} error={errors.address} hint={form.kind === 'HTTP' ? 'For example https://shop.example.com' : 'For example db1.example.com:5432'} />
		{#if form.kind === 'HTTP'}
			<Field id="c-status" label="Expected status" bind:value={form.status} inputmode="numeric" hint="200 means the page is fine." />
			<Field id="c-word" label="A word on the page (optional)" bind:value={form.word} hint="The check fails if the page does not contain it." />
		{/if}
		<div class="three">
			<Field id="c-every" label="Every (seconds)" bind:value={form.every} inputmode="numeric" />
			<Field id="c-fails" label="Alert after (failures)" bind:value={form.fails} inputmode="numeric" />
			<Field id="c-oks" label="Back after (successes)" bind:value={form.oks} inputmode="numeric" />
		</div>
		<div class="field">
			<label for="c-from">Check from</label>
			<select id="c-from" value={uptime.single ? 'This server' : form.from} onchange={(e) => (form.from = e.currentTarget.value)}>
				{#each uptime.single ? ['This server'] : ['web1', 'web2', 'db1', 'This server'] as s (s)}<option>{s}</option>{/each}
			</select>
			<p class="hint">Choose a server that does not run the site, so an outage there is still seen.</p>
		</div>
		<div class="actions end">
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
			<button type="submit" class="primary">{editing ? 'Save check' : 'Add check'}</button>
		</div>
	</form>
</Dialog>

<style>
	.alert {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--red);
		border-radius: 0.75rem;
	}
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0 0 1rem;
		font-weight: 600;
	}
	button.name {
		font-weight: 600;
		text-align: left;
		padding-inline: 0;
		min-width: 0;
	}
	.addr {
		font-weight: 400;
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
	.three {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 9rem), 1fr));
		gap: 0 0.75rem;
		align-items: end;
	}
	.end {
		justify-content: flex-end;
	}
</style>
