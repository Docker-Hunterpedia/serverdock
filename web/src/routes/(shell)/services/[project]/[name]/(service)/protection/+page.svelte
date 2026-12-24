<script lang="ts">
	// Service > Protection (plan 0040, G): the state its server confirmed, Under attack, the settings
	// and the rules. Loaded when opened and by Refresh; nothing polls. A member reads and changes nothing.
	import { onDestroy, onMount, untrack } from 'svelte';
	import { page } from '$app/state';
	import { setStepUpHandler } from '../../../../../../../lib/api';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import GuardAttack from '../../../../../../../lib/GuardAttack.svelte';
	import GuardRules from '../../../../../../../lib/GuardRules.svelte';
	import GuardStatus from '../../../../../../../lib/GuardStatus.svelte';
	import StepUpDialog from '../../../../../../../lib/StepUpDialog.svelte';
	import { consoleOff, OFF_SENTENCE, CHECK_SENTENCE, FIELD_LABELS, PERMISSIONS, PROBE_PATHS, RESTART_SENTENCE, SIGN_IN_PATHS, reasonWord, type Form } from '../../../../../../../lib/guard';
	import { can } from '../../../../../../../lib/me.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { GuardForm } from '../../../../../../../lib/guardform.svelte';
	import { absolute } from '../../../../../../../lib/time';

	const ctx = useService();
	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	const canEdit = $derived(can('guard.set'));

	const g = new GuardForm(ctx);
	const guard = $derived(g.guard);
	const form = $derived(g.form);
	const base = $derived(g.base);
	const bad = $derived(g.bad);
	let skipWatch = $state(false);
	let stepUp: StepUpDialog | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	g.askSwitchOn = () => Promise.resolve( confirmDialog?.ask({ title: 'Switch the protection on again?', lines: [OFF_SENTENCE, 'Saving switches it on again, with all its settings and rules.'], confirm: 'Save and switch on' }));

	$effect(() => {
		const r = ref;
		untrack(() => {
			skipWatch = false;
			void g.open(r);
		});
	});
	onMount(() => {
		setStepUpHandler((why, verb) => stepUp!.ask(why, verb));
		ctx.extraRefresh = () => {
			g.changes = [];
			void g.load();
		};
	});
	onDestroy(() => {
		g.abort();
		setStepUpHandler(undefined);
		ctx.extraRefresh = undefined;
	});

	async function save(e: Event) {
		e.preventDefault();
		if (await g.save({ skip_watch: newlyOn && skipWatch })) skipWatch = false;
	}

	const skipped = $derived(new Set((form?.probes_skip ?? '').split('\n').filter(Boolean)));
	function skip(path: string, on: boolean) {
		const s = new Set(skipped);
		if (on) s.add(path);
		else s.delete(path);
		g.form!.probes_skip = [...s].sort().join('\n');
	}
	const addSignIn = () => (g.form!.sensitive_paths = [...new Set([...g.form!.sensitive_paths.split('\n').filter(Boolean), ...SIGN_IN_PATHS])].join('\n'));
	const wide = (c: string) => Number(/\/(\d+)$/.exec(c)?.[1] ?? 128) < (c.includes(':') ? 48 : 24);
	const wideProxy = $derived(!!form && !!form.proxy_header && form.proxy_cidrs.split(/[\s,]+/).some(wide));
	const counted = (o: Record<string, number> | undefined) => Object.entries(o ?? {});
	const newlyOn = $derived(!!form && !!base && ((form.probes === 'on' && base.probes !== 'on') || (form.bans === 'on' && base.bans !== 'on')));
	const summary = $derived(form ? (Object.keys(FIELD_LABELS) as (keyof Form)[]).filter((k) => !k.startsWith('log_') && k !== 'request_id' && k !== 'proxy_cidrs') : []);
	const shown = (v: string | boolean) => (typeof v === 'boolean' ? (v ? 'on' : 'off') : v.replace(/\n/g, ', ') || 'none');
	const invalid = (k: keyof Form) => (bad?.field === k ? 'true' : undefined);
</script>

<StepUpDialog bind:this={stepUp} />
<ConfirmDialog bind:this={confirmDialog} />

{#snippet box(k: keyof Form, label: string)}
	<label class="chk"><input type="checkbox" id="g-{k}" checked={!!form![k]} onchange={(e) => Object.assign(g.form!, { [k]: e.currentTarget.checked })} /> {label}</label>
{/snippet}
{#snippet text(k: keyof Form, label: string, hint: string, rows: number)}
	<div class="field">
		<label for="g-{k}">{label}</label>
		{#if rows}
			<textarea id="g-{k}" {rows} value={String(form![k])} oninput={(e) => Object.assign(g.form!, { [k]: e.currentTarget.value })} autocapitalize="none" spellcheck="false" aria-describedby={bad?.field === k ? `g-${k}-hint g-${k}-error` : `g-${k}-hint`} aria-invalid={invalid(k)}></textarea>
		{:else}
			<input id="g-{k}" inputmode="numeric" autocomplete="off" value={String(form![k])} oninput={(e) => Object.assign(g.form!, { [k]: e.currentTarget.value })} aria-describedby={bad?.field === k ? `g-${k}-hint g-${k}-error` : `g-${k}-hint`} aria-invalid={invalid(k)} />
		{/if}
		<p id="g-{k}-hint" class="hint">{hint}</p>
		{#if bad?.field === k}<p id="g-{k}-error" class="error">{bad.error}</p>{/if}
	</div>
{/snippet}
{#snippet choose(k: keyof Form, label: string, options: [string, string][])}
	<div class="field">
		<label for="g-{k}">{label}</label>
		<select id="g-{k}" value={String(form![k])} onchange={(e) => Object.assign(g.form!, { [k]: e.currentTarget.value })}>
			{#each options as [v, t] (v)}<option value={v}>{t}</option>{/each}
		</select>
	</div>
{/snippet}

{#if !guard || !form}
	<p class="note">{g.failed ? '◌ Status unknown: could not load the protection. Use Refresh to try again.' : 'Loading the protection…'}</p>
{:else}
	<div class="stack">
		<Card id="guard-state" title="Protection" subpage testid="guard-card">
			{#if g.failed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the protection again. What is shown may be out of date.</p>{/if}
			<GuardStatus status={guard.status} server={guard.server} />
			{#if guard.probes_watch_until}<p>The probe pack only watches until {absolute(guard.probes_watch_until)}, then it refuses.</p>{/if}
			{#if guard.bans_watch_until}<p>Bans only watch until {absolute(guard.bans_watch_until)}, then they apply.</p>{/if}
			{#if guard.counters}
				{@const c = guard.counters}
				<h3>Since the server's proxy started</h3>
				{#if !counted(c.refused).length && !counted(c.watched).length}<p>Nothing refused.</p>{/if}
				{#if counted(c.refused).length}<p data-testid="refused">Refused or slowed: {counted(c.refused).map(([k, n]) => `${reasonWord(k)} ${n}`).join(', ')}.</p>{/if}
				{#if counted(c.watched).length}<p data-testid="watched">Would have been refused (watch): {counted(c.watched).map(([k, n]) => `${reasonWord(k)} ${n}`).join(', ')}.</p>{/if}
				{#if c.bans_full}<p><strong>The ban table is full.</strong></p>{/if}
				{#if c.signin_until}<p>Sign-in abuse was seen: a browser check is on for that path until {absolute(c.signin_until)}.</p>{/if}
				{#if c.missing?.includes('country')}<p>Country data by <a href="https://db-ip.com" target="_blank" rel="noopener noreferrer">DB-IP.com</a> (opens db-ip.com) is not on this server yet.</p>{/if}
			{/if}
			<p class="small">{RESTART_SENTENCE} A new rule or ban does not end a WebSocket or a download that is already running.</p>
		</Card>

		<Card id="guard-attack" title="Under attack">
			<GuardAttack service={ref} until={guard.attack_until} domains={guard.domains} off={consoleOff(guard.status)} {canEdit} onsaved={g.saved} onfail={(m) => void ctx.alert(m)} />
		</Card>

		<Card id="guard-rules" title="Rules">
			<GuardRules service={ref} {guard} canEdit={can('guard.rules_set')} reload={async () => void (await g.load())} onsaved={g.saved} onfail={(m) => void ctx.alert(m)} />
		</Card>

		{#if !canEdit}
			<Card id="guard-settings" title="Settings">
				<p class="small">Only an administrator can change these.</p>
				<dl class="kv wide">{#each summary as k (k)}<dt>{FIELD_LABELS[k]}</dt><dd>{shown(form[k])}</dd>{/each}</dl>
			</Card>
		{:else}
			<form onsubmit={save} novalidate class="stack">
				{#if g.changes.length}
					<div class="unknown-note" data-testid="settings-changes">
						<p>Changed by somebody else:</p>
						<ul>{#each g.changes as c, i (i)}<li>{c}</li>{/each}</ul>
					</div>
				{/if}
				<Card id="guard-way" title="The way in">
					{@render box('cloudflare_only', 'Only through Cloudflare')}
					<p class="small">Other Cloudflare customers still get through; a tunnel closes this.{#if guard.counters?.refused?.cf_only}{' '}{guard.counters.refused.cf_only} requests were refused for this.{/if}</p>
					{@render choose('proxy_header', 'A proxy of your own in front of the server', [['', 'No'], ['X-Forwarded-For', 'Yes, it sends X-Forwarded-For'], ['X-Real-IP', 'Yes, it sends X-Real-IP']])}
					{#if form.proxy_header}
						{@render text('proxy_cidrs', 'The proxy\'s addresses or ranges', 'At most 16, one per line.', 3)}
						{#if wideProxy}<p class="unknown-note">A range wider than /24 (IPv6 /48): anyone who rents an address there can forge visitors.</p>{/if}
					{/if}
				</Card>

				<Card id="guard-limits" title="Limits">
					{@render text('visitor_per_min', 'Requests a minute per visitor', 'Empty: no limit. 600 is a good start. A rule limits single paths.', 0)}
					{@render text('visitor_burst', 'Burst per visitor', 'Empty with a limit: 100.', 0)}
					{@render text('app_per_min', 'Requests a minute for the whole app', 'Empty: no limit. A quarter is kept for visitors with a pass.', 0)}
				</Card>

				<Card id="guard-bans" title="Probe pack and bans">
					{@render choose('probes', 'Probe pack: paths only scanners ask for', [['off', 'Off'], ['watch', 'Watch (only counts)'], ['on', 'On']])}
					<details class="more">
						<summary>Switch single probe paths off ({skipped.size} off)</summary>
						<p class="small">Tick a path that your app really serves.</p>
						<div class="paths">{#each PROBE_PATHS as p (p)}<label class="chk"><input type="checkbox" checked={skipped.has(p)} onchange={(e) => skip(p, e.currentTarget.checked)} /> <code>{p}</code></label>{/each}</div>
					</details>
					{@render choose('bans', 'Bans of addresses that keep probing', [['off', 'Off'], ['watch', 'Watch (only counts)'], ['on', 'On']])}
					{#if newlyOn}<label class="chk"><input type="checkbox" bind:checked={skipWatch} /> Refuse at once, without 24 hours of watch first</label>{/if}
					<p class="small">10 probe paths in 10 minutes or 30 missing pages in an hour: a ban of 15 minutes, doubling up to 24 hours. Visitors through Cloudflare are slowed instead. A scanner that pretends to be cross-site is never banned. Bans are kept in memory and forgotten on restart. Looking for slow scans does not work during a large attack.</p>
					{@render box('signin_detect', 'Detect sign-in abuse from many networks')}
					<p class="small">It works only while bans are On and past their 24 hours of watch, and for the sensitive paths below. It needs visitors with a proven address, so an app reached only through Cloudflare or a tunnel does not get it.</p>
				</Card>

				<Card id="guard-sensitive" title="Sensitive paths">
					{@render text('sensitive_paths', 'Sensitive paths', 'Prefixes, one per line, at most 16.', 3)}
					<p class="acts"><button type="button" onclick={addSignIn}>Add the usual sign-in pages</button></p>
					{@render box('sensitive_tor', 'Refuse Tor on these paths')}
					{@render box('sensitive_hosting', 'Refuse hosting networks on these paths')}
					{@render box('sensitive_tools', 'Refuse known tools (curl, scrapers) on these paths')}
				</Card>

				<Card id="guard-check" title="Browser check">
					{@render box('browser_check', 'Check browsers before they reach the app')}
					<p class="small">{CHECK_SENTENCE}</p>
					{#if guard.domains === 0}<p class="unknown-note">This app has only a public port, so it cannot have the check.</p>
					{:else}<p class="small">While the check is on, the public port of this app answers 403.</p>{/if}
					{@render text('excluded', 'Excluded prefixes', 'One per line. They never see the check and never give a strike.', 3)}
				</Card>

				<Card id="guard-headers" title="Security headers">
					{@render box('nosniff', 'X-Content-Type-Options: nosniff')}
					{@render choose('referrer', 'Referrer-Policy', [['', 'Not set'], ...['no-referrer', 'same-origin', 'strict-origin', 'strict-origin-when-cross-origin'].map((v): [string, string] => [v, v])])}
					{@render choose('frame', 'Who may frame the app', [['', 'Not set'], ['deny', 'Nobody'], ['sameorigin', 'Only this site']])}
					{@render choose('permissions', 'Permissions-Policy', [['', 'Not set'], ...PERMISSIONS.map((p): [string, string] => [p.value, p.label]), ...(form.permissions && !PERMISSIONS.some((p) => p.value === form!.permissions) ? [[form.permissions, `Custom: ${form.permissions}`] as [string, string]] : [])])}
					{@render text('hsts_days', 'HSTS: days a browser insists on HTTPS', 'Empty: not sent. Only on HTTPS that this server ends itself.', 0)}
					{#if Number(form.hsts_days) > 30}<p class="unknown-note">A browser remembers this: for that long it refuses this name without HTTPS, and you cannot take it back from visitors who already came.</p>{/if}
					<p class="small">A header the app sets itself is never changed.</p>
				</Card>

				{#if consoleOff(guard.status)}<p class="unknown-note">{OFF_SENTENCE} Saving switches it on again.</p>{/if}
				<p class="actions"><button type="submit" class="primary" aria-disabled={g.busy ? 'true' : undefined}>Save protection</button></p>
			</form>
		{/if}
	</div>
{/if}

<style>
	h3 {
		margin: 1rem 0 0.5rem;
		font-size: 1rem;
	}
	form {
		margin: 0;
	}
	.chk {
		display: flex;
		overflow-wrap: anywhere;
	}
	.paths {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(15rem, 100%), 1fr));
		gap: 0 1rem;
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
	textarea[aria-invalid='true'] {
		border: 2px solid var(--red);
	}
	dd {
		overflow-wrap: anywhere;
	}
</style>
