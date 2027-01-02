<script lang="ts">
	import Badge from './Badge.svelte';
	import Line from './Line.svelte';
	import ActionRow from './ActionRow.svelte';
	// The rules of one app, or (service '') of all apps (plan 0040, C). The list is saved whole, with
	// the version it was read at. A rule that would refuse the person saving it wants a tick; a
	// change made meanwhile by somebody else is shown and the typed rule is kept.
	import { visible } from './labels';
	import { tick } from 'svelte';
	import { ApiError, unknownOutcome } from './api';
	import Alerts from './Alerts.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';
	import { DBIP_URL, focusStatus, getGuard, guardChange, lost, type Guard, type Rule } from './guard';
	import { ruleSummary, ruleDifferences, privateAddresses, EU_EEA, PATH_PRESETS } from './guardrules';
	import { absolute } from './time';

	type Props = {
		service: string;
		guard: Guard;
		canEdit: boolean;
		/** false: only the form, opened from elsewhere (Block from a row of the request log). */
		listed?: boolean;
		/** Loads the protection again; the page shows what the server says. */
		reload: () => Promise<void>;
		onsaved: (message: string) => void | Promise<void>;
		onfail: (message: string) => void;
	};
	let { service, guard, canEdit, listed = true, reload, onsaved, onfail }: Props = $props();

	const blank = () => ({ id: 0, name: '', action: 'block', state: 'on', cidrs: '', countries: '', countries_not: false, tor: false, hosting: false, paths: '', methods: '', agents: '', per_min: '', until: '' });
	let f = $state(blank());
	let version = 0;
	let base: Rule[] = [];
	let keptUntil = '';
	let error = $state('');
	let links: { id: string; text: string }[] = $state([]);
	let bad = $state('');
	let changes: string[] = $state([]);
	let needsAck = $state(false);
	let ack = $state(false);
	let busy = $state(false);
	let title = $state('Add a rule');
	let dialog: Dialog | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();

	/** A time as a datetime-local field takes it, in UTC: the list shows end times in UTC too. */
	const utc = (d: Date) => d.toISOString().slice(0, 16);
	const lines = (s: string) => s.split(/[\n,]/).map((x) => x.trim()).filter(Boolean);

	export function openNew(prefill: Partial<ReturnType<typeof blank>> = {}, endsInHours = 0) {
		f = { ...blank(), ...prefill };
		if (endsInHours) f.until = utc(new Date(Date.now() + endsInHours * 3_600_000));
		begin('Add a rule');
	}
	function edit(r: Rule) {
		const m = r.match;
		f = {
			id: r.id ?? 0,
			name: r.name,
			action: r.action,
			state: r.state || 'on',
			cidrs: (m.cidrs ?? []).join('\n'),
			countries: (m.countries ?? []).join(', '),
			countries_not: !!m.countries_not,
			tor: !!m.networks?.includes('tor'),
			hosting: !!m.networks?.includes('hosting'),
			paths: (m.paths ?? []).join('\n'),
			methods: (m.methods ?? []).join(', '),
			agents: (m.user_agent ?? []).join('\n'),
			per_min: r.per_min ? String(r.per_min) : '',
			until: r.until ? utc(new Date(r.until)) : ''
		};
		begin(`Edit rule ${visible(r.name)}`);
	}
	function begin(t: string) {
		title = t;
		keptUntil = f.until;
		error = '';
		links = [];
		bad = '';
		changes = [];
		needsAck = false;
		ack = false;
		busy = false;
		version = guard.version;
		base = guard.rules;
		dialog?.open();
	}

	type Bad = { field: string; label: string; error: string };
	function toRule(): Rule | Bad {
		if (!f.name.trim()) return { field: 'rule-name', label: 'Name', error: 'Give the rule a name.' };
		const networks = [...(f.tor ? ['tor'] : []), ...(f.hosting ? ['hosting'] : [])];
		const countries = lines(f.countries).map((c) => c.toUpperCase());
		if (countries.some((c) => !/^[A-Z]{2}$/.test(c))) return { field: 'rule-countries', label: 'Countries', error: 'A country is two letters, such as DE.' };
		if (f.action === 'limit' && !/^[1-9]\d*$/.test(f.per_min.trim())) return { field: 'rule-rate', label: 'Requests a minute', error: 'Give the rate: requests a minute.' };
		let until: string | undefined;
		if (f.until) {
			const d = new Date(`${f.until}Z`);
			if (Number.isNaN(d.getTime())) return { field: 'rule-until', label: 'Ends', error: 'The end time is not a date and time.' };
			// an end that was not touched is sent as it was stored, seconds included
			const old = base.find((r) => r.id === f.id)?.until;
			until = f.until === keptUntil && old ? old : d.toISOString().replace(/\.\d{3}Z$/, 'Z');
		}
		const only = f.action === 'only';
		return {
			...(f.id ? { id: f.id } : {}),
			name: f.name.trim(),
			action: f.action,
			state: f.state,
			until,
			...(f.action === 'limit' ? { per_min: Number(f.per_min) } : {}),
			match: {
				...(lines(f.cidrs).length ? { cidrs: lines(f.cidrs) } : {}),
				...(!only && countries.length ? { countries, countries_not: f.countries_not } : {}),
				...(!only && networks.length ? { networks } : {}),
				...(!only && lines(f.paths).length ? { paths: lines(f.paths) } : {}),
				...(!only && lines(f.methods).length ? { methods: lines(f.methods).map((x) => x.toUpperCase()) } : {}),
				...(!only && lines(f.agents).length ? { user_agent: f.agents.split('\n').map((x) => x.trim()).filter(Boolean) } : {})
			}
		};
	}

	async function refuse(message: string, to: { id: string; text: string }[] = []) {
		error = message;
		links = to;
		await tick();
		dlgAlerts?.focus();
	}
	const said = (done: string, out: { notice?: string }) => (out.notice ? `${done} ${out.notice}` : done);
	const save = (rules: Rule[], v: number, ackLockout: boolean) => guardChange<{ notice?: string }>('guard.rules_set', { ...(service ? { service } : {}), version: v, rules, ack_lockout: ackLockout });

	async function submit(e: Event) {
		e.preventDefault();
		if (busy) return;
		const rule = toRule();
		bad = 'field' in rule ? rule.field : '';
		if ('field' in rule) return refuse(rule.error, [{ id: rule.field, text: rule.label }]);
		busy = true;
		error = '';
		links = [];
		const list = f.id ? base.map((r) => (r.id === f.id ? rule : r)) : [...base, rule];
		try {
			const out = await save(list, version, needsAck && ack);
			dialog?.close();
			// onsaved loads again: once
			await onsaved(said(`Saved the rule ${visible(rule.name)}.`, out));
			await focusStatus();
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			else if (err.code === 'needs_ack') {
				needsAck = true;
				ack = false;
				await refuse('These rules would refuse the address you are using. Nothing was saved.', [{ id: 'rule-ack', text: 'Save anyway' }]);
			} else if (err.code === 'guard_changed') await rebase();
			else if (lost(err)) await refuse(unknownOutcome('close this and look at the list before saving again'));
			else await refuse(err.message);
		} finally {
			busy = false;
		}
	}

	/** The page's own reload, after a failure: it says what it cannot read itself. */
	const again = () => reload().catch((e) => {
		if (!(e instanceof ApiError)) throw e;
	});

	/** Somebody else saved: take their list, keep what was typed, and say the difference. */
	async function rebase() {
		let now: Guard;
		try {
			now = await getGuard(service);
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			return refuse('The rules were changed meanwhile and could not be loaded again. Nothing was saved: close this and use Refresh.');
		}
		changes = ruleDifferences(base, now.rules);
		if (f.id && !now.rules.some((r) => r.id === f.id)) {
			changes = [...changes, 'The rule you are editing was removed. Saving adds it again.'];
			f.id = 0;
		}
		base = now.rules;
		version = now.version;
		await again();
		await refuse('The protection was changed meanwhile. Nothing was saved. Your input is kept: check the changes below and save again.');
	}

	async function remove(r: Rule) {
		const v = guard.version;
		const rules = guard.rules.filter((x) => x.id !== r.id);
		const ok = await confirmDialog?.ask({ title: `Remove the rule ${visible(r.name)}?`, lines: [visible(ruleSummary(r)), 'It stops applying to new requests once the server has the change.'], confirm: 'Remove rule', danger: true });
		if (!ok) return;
		await removeAs(r, rules, v, false);
	}
	async function removeAs(r: Rule, rules: Rule[], v: number, ackLockout: boolean): Promise<void> {
		try {
			const out = await save(rules, v, ackLockout);
			await onsaved(said(`Removed the rule ${visible(r.name)}.`, out));
			await focusStatus();
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			else if (err.code === 'needs_ack' && !ackLockout) {
				const ok = await confirmDialog?.ask({ title: 'Remove anyway?', lines: ['Without this rule the others would refuse the address you are using. Nothing was removed yet.'], confirm: 'Remove anyway', danger: true });
				if (ok) await removeAs(r, rules, v, true);
				else await onsaved('Nothing was removed.');
			} else {
				await again();
				onfail(lost(err) ? unknownOutcome('look at the list before trying again') : err.code === 'guard_changed' ? 'The rules were changed meanwhile. Nothing was removed: the list now shows what is saved.' : err.message);
			}
		}
	}

	function preset(i: number) {
		const p = PATH_PRESETS[i];
		f = { ...f, action: 'limit', paths: p.paths, per_min: String(p.per_min), name: f.name || p.name };
	}

	const wrong = (id: string, hint = '') => ({
		'aria-invalid': bad === id ? ('true' as const) : undefined,
		'aria-describedby': [hint, bad === id ? `${id}-error` : ''].filter(Boolean).join(' ') || undefined
	});
	const byAddress = $derived((f.action === 'only' || f.action === 'allow') && privateAddresses(lines(f.cidrs)));
	const columns = $derived([
		{ key: 'name', label: 'Rule' },
		{ key: 'what', label: 'What it does', phone: 'detail' },
		{ key: 'state', label: 'State', phone: 'state' },
		{ key: 'ends', label: 'Ends', phone: 'row' },
		...(canEdit ? [{ key: 'do', label: 'Actions', phone: 'actions' }] : [])
	]);
</script>

<ConfirmDialog bind:this={confirmDialog} />

{#if listed}
	{#if guard.addresses_hidden}<p class="small">The addresses of the rules are not shown to you.</p>{/if}
	<ResponsiveTable caption={service ? `Rules of ${service}` : 'Rules for all apps'} hideCaption {columns} rows={guard.rules} rowKey={(r: Rule) => r.id ?? r.name} rowLabel={(r: Rule) => r.name} empty="No rules.">
		{#snippet phone(r: Rule)}
			<Line about="rule {visible(r.name)}" menu={[{ label: 'Edit', onpick: () => edit(r) }, { label: 'Remove', danger: true, onpick: () => remove(r) }]} facts={[visible(ruleSummary(r, guard.addresses_hidden)), r.until ? `ends ${absolute(r.until)}` : 'no end']}>
				{#snippet name()}{visible(r.name)}{/snippet}
				{#snippet badge()}{#if r.state === 'off'}<Badge symbol="○" word="Off" tone="dashed" />{:else if r.state === 'watch'}<Badge symbol="◐" word="Watch (only counts)" />{:else}<Badge icon="ok" word="On" />{/if}{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(r: Rule, key: string)}
			{#if key === 'name'}<span class="long">{visible(r.name)}</span>
			{:else if key === 'what'}<span class="long">{visible(ruleSummary(r, guard.addresses_hidden))}</span>
			{:else if key === 'state'}{r.state === 'off' ? 'Off' : r.state === 'watch' ? 'Watch (only counts)' : 'On'}
			{:else if key === 'ends'}{r.until ? absolute(r.until) : 'No end'}
			{:else}<span class="acts"><button type="button" onclick={() => edit(r)}>Edit<span class="sr"> rule {visible(r.name)}</span></button><button type="button" onclick={() => remove(r)}>Remove<span class="sr"> rule {visible(r.name)}</span></button></span>{/if}
		{/snippet}
	</ResponsiveTable>
	{#if guard.rules.some((r) => r.match.countries?.length)}<p class="small">Country data by <a href={DBIP_URL} target="_blank" rel="noopener noreferrer">DB-IP.com</a> (opens db-ip.com).</p>{/if}
	{#if canEdit}
		<ActionRow name="New rule">
			It does not end a WebSocket or a download that is already running.
			{#snippet action()}<button type="button" onclick={() => openNew()}>Add a rule</button>{/snippet}
		</ActionRow>
	{/if}
{/if}

{#snippet why(id: string)}{#if bad === id}<p id="{id}-error" class="error">{error}</p>{/if}{/snippet}

<Dialog bind:this={dialog} {title}>
	<form onsubmit={submit} novalidate>
		<Alerts bind:this={dlgAlerts} {error} {links} />
		{#if changes.length}
			<div class="unknown-note" data-testid="rule-changes">
				<p>Changed by somebody else:</p>
				<ul>{#each changes as c, i (i)}<li class="long">{visible(c)}</li>{/each}</ul>
			</div>
		{/if}
		<div class="field"><label for="rule-name">Name</label><input id="rule-name" bind:value={f.name} maxlength="64" autocomplete="off" {...wrong('rule-name')} />{@render why('rule-name')}</div>
		<div class="field">
			<label for="rule-action">Action</label>
			<select id="rule-action" bind:value={f.action}>
				<option value="allow">Always allow</option>
				<option value="block">Block</option>
				{#if service}<option value="only">Only these addresses</option>{/if}
				<option value="limit">Limit a rate</option>
				<option value="check">Browser check</option>
			</select>
		</div>
		{#if f.action === 'limit'}
			<p class="acts">{#each PATH_PRESETS as p, i (p.name)}<button type="button" onclick={() => preset(i)}>Preset: {p.name}</button>{/each}</p>
			<div class="field"><label for="rule-rate">Requests a minute</label><input id="rule-rate" bind:value={f.per_min} inputmode="numeric" autocomplete="off" {...wrong('rule-rate')} />{@render why('rule-rate')}</div>
		{/if}
		{#if f.action !== 'check'}
			<div class="field">
				<label for="rule-cidrs">Addresses or ranges</label>
				<textarea id="rule-cidrs" rows="3" bind:value={f.cidrs} autocapitalize="none" spellcheck="false" aria-describedby="rule-cidrs-hint"></textarea>
				<p id="rule-cidrs-hint" class="hint">One per line, for example 203.0.113.0/24.</p>
			</div>
		{/if}
		{#if byAddress}<p class="unknown-note">Everyone who comes through a proxy on this machine or network gets in with these addresses.</p>{/if}
		{#if f.action === 'block' && f.cidrs.trim() && guard.claimed_domain}<p class="unknown-note">{guard.claimed_domain} is behind Cloudflare: somebody who calls this server directly can claim another address and get around this block.</p>{/if}
		{#if f.action !== 'only'}
			<div class="field">
				<label for="rule-paths">Path prefixes</label>
				<textarea id="rule-paths" rows="2" bind:value={f.paths} autocapitalize="none" spellcheck="false"></textarea>
			</div>
			<div class="field">
				<label for="rule-countries">Countries (two letters)</label>
				<input id="rule-countries" bind:value={f.countries} autocomplete="off" {...wrong('rule-countries', 'rule-countries-hint')} />
				<p id="rule-countries-hint" class="hint">For example DE, AT. Country data by <a href={DBIP_URL} target="_blank" rel="noopener noreferrer">DB-IP.com</a> (opens db-ip.com).</p>
				{@render why('rule-countries')}
			</div>
			<p class="acts"><button type="button" onclick={() => (f.countries = EU_EEA)}>Fill in the EU and EEA</button></p>
			<label class="chk"><input type="checkbox" bind:checked={f.countries_not} /> Every country except these</label>
			{#if f.action === 'block' && f.countries_not && f.countries.trim()}<p class="unknown-note">"Only these countries" is a filter, not a lock: a VPN or another Cloudflare customer gets around it.</p>{/if}
			<fieldset>
				<legend>Kind of network</legend>
				<label class="chk"><input type="checkbox" bind:checked={f.tor} /> Tor exits</label>
				<label class="chk"><input type="checkbox" bind:checked={f.hosting} /> Hosting networks</label>
			</fieldset>
			<div class="field"><label for="rule-methods">Methods</label><input id="rule-methods" bind:value={f.methods} autocomplete="off" aria-describedby="rule-methods-hint" /><p id="rule-methods-hint" class="hint">For example POST, PUT. Empty: any.</p></div>
			<div class="field"><label for="rule-agents">Text in the user agent</label><textarea id="rule-agents" rows="2" bind:value={f.agents} spellcheck="false"></textarea></div>
		{/if}
		<div class="field">
			<label for="rule-state">State</label>
			<select id="rule-state" bind:value={f.state}>
				<option value="on">On</option>
				<option value="watch">Watch (only counts)</option>
				<option value="off">Off</option>
			</select>
		</div>
		<div class="field">
			<label for="rule-until">Ends (UTC)</label>
			<input id="rule-until" type="datetime-local" bind:value={f.until} {...wrong('rule-until', 'rule-until-hint')} />
			<p id="rule-until-hint" class="hint">Empty: no end.{#if f.action === 'only'}{' '}An older version of ServerDock does not know this rule: going back to one would open the app to everyone. "Only these" with an end time closes the app when the end is reached, or at once without a lasting entry beside it.{/if}</p>
			{@render why('rule-until')}
		</div>
		{#if needsAck}
			<label class="chk"><input id="rule-ack" type="checkbox" bind:checked={ack} /> Save anyway, although these rules would refuse the address I am using</label>
		{/if}
		<p class="small">A new rule does not end a WebSocket or a download that is already running.</p>
		<div class="actions">
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save rule</button>
		</div>
	</form>
</Dialog>

<style>
	.chk {
		display: flex;
	}
	.long {
		overflow-wrap: anywhere;
		white-space: pre-line;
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
