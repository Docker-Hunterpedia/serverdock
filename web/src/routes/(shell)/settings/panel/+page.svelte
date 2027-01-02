<script lang="ts">
	import { screen } from '../../../../lib/screen.svelte';
	import ActionRow from '../../../../lib/ActionRow.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	// Settings > Panel address (plan 0006 step 13, UI item 6): the panel domain, its state and the
	// break-glass switch that keeps the IP address working. Saving and clearing need a fresh
	// code (step-up). The page asks again only while the domain is "Setting up" and the page is
	// visible: every 5 s for 2 minutes, then every 15 s, for at most 10 minutes.
	import { beforeNavigate, goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../lib/DnsResult.svelte';
	import DomainMessage from '../../../../lib/DomainMessage.svelte';
	import DomainState from '../../../../lib/DomainState.svelte';
	import Field from '../../../../lib/Field.svelte';
	import RecordList from '../../../../lib/RecordList.svelte';
	import RecordResult from '../../../../lib/RecordResult.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../lib/api';
	import { Poller } from '../../../../lib/domainwatch.svelte';
	import { checkDomain, checkFailure, dnsAnnouncement, panelStatus, recordsHint, rememberAddrs, type DnsCheck, type KeepIPSet, type PanelSet, type PanelStatus } from '../../../../lib/domains';
	import { listZones, removalLines, zoneFor, type RecordResultOut, type Schemas, type Zone } from '../../../../lib/dns';
	import { mutationMessage, notDone } from '../../../../lib/services';

	let st: PanelStatus | undefined = $state();
	let editing = $state(false);
	let domain = $state('');
	let domainError = $state('');
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let checking = $state(false);
	let result: DnsCheck | undefined = $state();
	let stale = $state(false); // a poll failed: what is shown may be out of date
	let keepOn = $state(false);
	let zones: Zone[] = $state([]);
	/** What the last change did to the panel's own DNS record. */
	let record: RecordResultOut | undefined = $state();
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let stepVerb = 'Confirm';
	let ctrl: AbortController | undefined;
	let destroyed = false;
	const poller = new Poller(
		(a, auto) => load(a, auto),
		() => settingUp,
		() => !st,
		() => void speak('Not checking any more. The domain is still setting up. Use Refresh to check again.')
	);

	const setUp = $derived(!!st?.domain);
	const trusted = $derived(!!st?.trusted);
	const here = $derived(typeof location === 'undefined' ? '' : location.host);
	const onDomain = $derived(!!st?.domain && location.hostname === st.domain);
	const flag = $derived(st?.keep_ip_source === 'flag');
	const showForm = $derived(!!st && (!setUp || editing));
	const settingUp = $derived(!!st?.domain && st.state === 'setting_up');

	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function say(t: string) {
		error = null;
		links = [];
		status = '';
		await tick();
		status = t;
	}
	async function fail(e: unknown, prefix = '') {
		if (e instanceof Cancelled) return say('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await stop(notDone(prefix, e));
	}

	/** A line for the status region that never clears a standing alert (polls use it). */
	async function speak(t: string) {
		status = '';
		await tick();
		status = t;
	}

	// The text of the alert that says a load failed: only that alert goes when a load works again.
	let loadMsg: string | null = null;

	/** `auto`: the page started this load itself (a timer, the tab becoming visible): it never moves focus. */
	async function load(announce: boolean, auto = false) {
		poller.clear();
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await panelStatus(c.signal);
			if (c !== ctrl || destroyed) return;
			const was = st;
			st = out;
			stale = false;
			if (loadMsg !== null) {
				const was = loadMsg;
				loadMsg = null;
				if (error === was) {
					error = null;
					links = [];
					void speak('Status is up to date.');
				}
			}
			keepOn = out.keep_ip;
			if (announce && was && !was.trusted && out.trusted && out.domain) await speak(`${out.domain} now has a trusted certificate.`);
			else if (announce && was && was.state !== out.state && out.domain) await speak(`${out.domain}: ${out.message ? out.message.heading.replace(/^\S+\s+/, '') : out.state}.`);
		} catch (e) {
			if (c !== ctrl || destroyed) return;
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (!st) {
				if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
				const m = 'Could not load the panel address. ' + (e instanceof ApiError ? mutationMessage(e) : '');
				loadMsg = m.trim();
				if (auto) {
					status = '';
					error = loadMsg;
					links = [];
				} else await stop(loadMsg);
				return;
			}
			// A failed poll: keep the last state, say it may be out of date, move no focus, and stop polling.
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			if (!stale) {
				stale = true;
				status = '';
				loadMsg = 'Status unknown: could not check again. What is shown may be out of date.';
				error = loadMsg;
				links = [];
			}
			poller.halt();
			return;
		}
		poller.schedule();
	}
	function restart() {
		poller.restart();
		return load(false);
	}

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepWhy, stepVerb));
		poller.start();
		void load(false);
		// Without them the page offers no record; everything else works.
		listZones().then(
			(z) => (zones = z.zones),
			() => {}
		);
	});
	onDestroy(() => {
		destroyed = true;
		poller.destroy();
		ctrl?.abort();
		setStepUpHandler(undefined);
	});
	beforeNavigate(() => confirm?.close());

	// The server ends the sessions when the panel stops using a name (plan 0041).
	const signOutLine = (old: string) =>
		location.hostname === old ? 'Everyone is signed out, you too: sign in again afterwards.' : 'Everyone else is signed out. You stay signed in here.';

	async function openForm() {
		editing = true;
		domain = st?.domain ?? '';
		result = undefined;
		await tick();
		document.getElementById('f-panel')?.focus();
	}
	async function cancelForm() {
		editing = false;
		result = undefined;
		domainError = '';
		await tick();
		document.getElementById('change-btn')?.focus();
	}
	async function focusHeading() {
		await tick();
		document.getElementById('panel-domain-h')?.focus();
	}

	async function checkDns() {
		const n = (showForm ? domain : (st?.domain ?? '')).trim().toLowerCase();
		if (checking) return;
		if (!n) {
			domainError = 'Enter a domain name such as panel.example.com.';
			return stop('Enter a domain name first, then check its DNS.', [{ id: 'f-panel', text: `Panel domain: ${domainError}` }]);
		}
		domainError = '';
		checking = true;
		result = undefined;
		status = `Checking DNS for ${n}…`;
		try {
			const r = await checkDomain(n);
			rememberAddrs(r);
			result = r;
			status = '';
			await tick();
			status = dnsAnnouncement(r) + (r.code === 'dns_cloudflare' ? ' For the panel: we advise against this.' : '');
		} catch (e) {
			status = '';
			if (e instanceof ApiError && e.status !== 401) await stop(checkFailure(e));
			else await fail(e);
		} finally {
			checking = false;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const n = domain.trim().toLowerCase();
		if (!n) {
			domainError = 'Enter a domain name such as panel.example.com.';
			return stop('The panel domain was not changed.', [{ id: 'f-panel', text: `Panel domain: ${domainError}` }]);
		}
		domainError = '';
		const ok = await confirm?.ask({
			title: `Use ${n} as the panel address?`,
			lines: [
				'Once the domain works, the IP address sends you to it, and signing in on the IP address is switched off, except over an SSH tunnel.',
				'Your first visit to the domain needs a new sign-in.',
				'Then you set up your authenticator again at the domain (a checklist shows in Settings › Security).',
				...(st?.domain && st.domain !== n ? [signOutLine(st.domain)] : []),
				...(st?.domain && st.domain !== n ? removalLines(st.records ?? []) : []),
				...(st?.domain && st.domain !== n ? [`Passkeys made for ${st.domain} stop working at ${n}. They work again only if you set ${st.domain} back. Add new passkeys at ${n}.`] : []),
				'You will be asked for a fresh code from your authenticator app.'
			],
			confirm: `Use ${n}`
		});
		if (!ok) return;
		busy = true;
		await say(`Saving the panel domain ${n}…`);
		stepWhy = `to change the panel address to ${n}`;
		stepVerb = `Use ${n}`;
		try {
			const out = await withStepUp(() => runAction<PanelSet>('panel.set_domain', { domain: n }));
			editing = false;
			result = undefined;
			domain = '';
			record = out.record_result ?? undefined;
			await restart();
			await say(out.applied ? `Saved. ServerDock is getting a certificate for ${n}. The IP address keeps working until it arrives.` : `Saved. ${out.notice ?? ''}`.trim());
			await focusHeading();
		} catch (err) {
			if (err instanceof ApiError && (err.status === 400 || err.status === 409)) {
				domainError = err.message;
				await stop('The panel domain was not changed.', [{ id: 'f-panel', text: `Panel domain: ${err.message}` }]);
			} else await fail(err, 'The panel domain was not changed: ');
		} finally {
			busy = false;
		}
	}

	async function clearDomain() {
		if (!st?.domain || busy) return;
		const n = st.domain;
		const ok = await confirm?.ask({
			title: `Stop using ${n} for the panel?`,
			lines: [`The panel is only reachable at https://${location.hostname === n ? 'the IP address of this server' : here} again, with its self-signed certificate. Signing in on the IP address works again. ServerDock keeps the stored certificate for ${n}.`, `Passkeys made for ${n} stop working until you set it back; sign in with your password and authenticator app.`, ...removalLines(st.records ?? []), signOutLine(n), 'You will be asked for a fresh code from your authenticator app.'],
			confirm: `Stop using ${n}`,
			danger: true
		});
		if (!ok) return;
		busy = true;
		await say(`Clearing the panel domain…`);
		stepWhy = `to stop using ${n} as the panel address`;
		stepVerb = `Stop using ${n}`;
		try {
			const out = await withStepUp(() => runAction<PanelSet>('panel.set_domain', {}));
			record = out.record_result ?? undefined;
			editing = false;
			await load(false);
			await say(`The panel no longer uses ${n}.`);
			await focusHeading();
		} catch (err) {
			await fail(err, 'The panel domain was not changed: ');
		} finally {
			busy = false;
		}
	}

	const zone = $derived(st?.domain ? zoneFor(st.domain, zones) : undefined);

	async function setRecord() {
		if (!st?.domain || !zone || busy) return;
		const n = st.domain;
		const own = !!st.records?.length;
		const ok = await confirm?.ask({
			title: own ? `Fix the DNS record of ${n}?` : `Create the DNS record of ${n}?`,
			lines: [`ServerDock ${own ? 'creates or corrects its own' : 'creates'} A and AAAA records of ${n} in the zone ${zone.zone}, with this server's entered address. The panel's record is always DNS only, never through Cloudflare's proxy. Records it did not make are not changed.`],
			confirm: own ? 'Fix the record' : 'Create the record'
		});
		if (!ok) return;
		busy = true;
		record = undefined;
		await say(`Asking Cloudflare about the record of ${n}…`);
		try {
			const out = await runAction<Schemas['PanelDnsSetOutput']>('panel.dns_set', {}, giveUpAfter(60_000));
			record = out.record_result;
			if (out.check) result = out.check;
			await load(false);
			await say(out.record_result.done ? `The DNS record of ${n} is right.` : `The DNS record of ${n} was not changed as asked: see below.`);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') await load(false);
			await fail(e, 'The record was not changed: ');
		} finally {
			busy = false;
		}
	}

	async function toggleKeep(e: Event) {
		if (flag || busy) return;
		const want = (e.currentTarget as HTMLInputElement).checked;
		const saved = st?.keep_ip ?? false;
		busy = true;
		keepOn = want;
		await say('Applying…');
		try {
			const out = await runAction<KeepIPSet>('panel.set_keep_ip', { on: want });
			await load(false);
			await say(out.notice || (out.keep_ip ? 'The IP address keeps working.' : 'The IP address now follows the panel domain once it works.'));
		} catch (err) {
			keepOn = saved;
			await fail(err, 'The change was not made: ');
		} finally {
			busy = false;
		}
	}

	const access = $derived.by(() => {
		if (!st) return '';
		if (onDomain) return `You open the panel at https://${here}.`;
		if (!st.domain) return `You open the panel at https://${here}. Its certificate is self-signed, so your browser warns you.`;
		if (st.trusted_for_redirects) return `You open the panel at https://${here}. Requests to this address are sent to the domain. Signing in on the IP address is switched off, except over an SSH tunnel.`;
		if (st.state === 'setting_up') return `You open the panel at https://${here}. Its certificate is self-signed.`;
		return `You open the panel at https://${here}. The domain doesn't work yet, so nothing is redirected.`;
	});
</script>

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />
<SettingsSection section="Panel address" />

<Alerts {error} {links} {status} bind:this={alerts} />
{#if record}<RecordResult result={record} />{/if}

{#if !st}
	{#if !error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => load(false)}>Try again</button></div>{/if}
{:else}
	{#if st.config_error}<DomainMessage message={{ code: 'proxy_config_failed', heading: '✕ Proxy configuration not applied', happened: `The proxy couldn't apply the latest configuration: ${st.config_error}. Apps keep serving with the previous configuration; new domains and changes wait.`, todo: 'Fix the cause, then press Try again.' }} />{/if}
	<section aria-labelledby="access-h">
		<h2 id="access-h">Current access</h2>
		<p>{access}</p>
		{#if st.trusted && st.domain && !onDomain}
			<p><a href="https://{st.domain}">Open the panel at https://{st.domain}</a></p>
		{/if}
	</section>

	<section aria-labelledby="panel-domain-h">
		<h2 id="panel-domain-h" tabindex="-1">Panel domain</h2>
		{#if setUp}
			<dl class="kv">
				<dt>Domain</dt><dd>{st.unicode || st.domain}</dd>
				<dt>HTTPS</dt><dd><DomainState domain={{ state: st.state ?? 'unknown', code: st.code, message: st.message }} /></dd>
			</dl>
			{#if st.message && st.state !== 'secure'}<DomainMessage message={st.message} />{/if}
			{#if st.no_roots}<p class="hint"><span aria-hidden="true">◌</span> This server has no system CA certificates, so ServerDock can't confirm the certificate is trusted.</p>{/if}
			{#if stale}
				<p class="note" data-testid="domains-unknown"><span aria-hidden="true">◌</span> Status unknown: could not check again. What is shown may be out of date.</p>
			{:else if poller.stopped}
				<p class="note" data-testid="polling-stopped">Not checking any more. The domain is still setting up, so this may be out of date.</p>
			{/if}
			{#if st.records?.length}<RecordList records={st.records} />{/if}
			{#if zone && !showForm}
				<ActionRow name="DNS record">
					Sets the panel’s record at Cloudflare, so the name points at this server.
					{#snippet action()}<button type="button" onclick={setRecord} aria-disabled={busy ? 'true' : undefined}>{st?.records?.length ? 'Fix the DNS record' : 'Create the DNS record'}</button>{/snippet}
				</ActionRow>
			{/if}
			{#if stale || poller.stopped}
				<div class="actions"><RefreshButton onclick={restart} /></div>
			{/if}
			{#if !showForm}
				{#if !trusted}
					<ActionRow name="Check DNS">
						Looks the domain up and says where it points.
						{#snippet action()}<button type="button" onclick={checkDns} aria-disabled={checking ? 'true' : undefined}>Check DNS</button>{/snippet}
					</ActionRow>
				{/if}
				<ActionRow name="Another domain">
					Moves the panel to a different name.
					{#snippet action()}<button type="button" id="change-btn" onclick={openForm}>Change panel domain</button>{/snippet}
				</ActionRow>
				<ActionRow name="No domain">
					The panel is then reached by the server’s IP address.
					{#snippet action()}<button type="button" onclick={clearDomain} aria-disabled={busy ? 'true' : undefined}>Clear panel domain</button>{/snippet}
				</ActionRow>
				{#if result}<div class="result"><DnsResult {result} /></div>{/if}
			{/if}
		{/if}

		{#if showForm}
			<form novalidate onsubmit={save} aria-busy={busy}>
				<Field
					id="f-panel"
					label="Panel domain"
					bind:value={domain}
					autocomplete="off"
					error={domainError}
					hint="A name for this panel, for example panel.example.com. Point it at this server first: {recordsHint()}. It must not be the name of an app domain. Use a parent domain that hosts no apps of other people."
				/>
				<div class="actions dns">
					<button type="button" onclick={checkDns} aria-disabled={checking ? 'true' : undefined} aria-describedby="check-h panel-result">Check DNS</button>
					<span class="hint nomargin" id="check-h">Checking is optional; you can save without it.</span>
				</div>
				<div id="panel-result" class="result">{#if result}<DnsResult {result} extra={result.code === 'dns_cloudflare' ? 'For the panel: we advise against this. Cloudflare can see everything you do here, including sign-in codes. Use a name that points straight to this server. You can still save.' : ''} />{/if}</div>
				<p class="banner"><strong>Before you save.</strong> Your first visit to the domain needs a new sign-in, because sign-in sessions belong to one address. Once the domain works, signing in on the IP address is switched off, except over an SSH tunnel.</p>
				<div class="actions">
					<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save panel domain</button>
					{#if setUp}<button type="button" onclick={cancelForm}>Cancel</button>{/if}
				</div>
			</form>
		{/if}
	</section>

	<section aria-labelledby="keep-h">
		<h2 id="keep-h">IP address</h2>
		<label class="chk">
			<input type="checkbox" role="switch" id="keep-switch" checked={keepOn} aria-disabled={flag || busy ? 'true' : undefined} aria-describedby="keep-h2" onchange={toggleKeep} onclick={(e) => { if (flag || busy) e.preventDefault(); }} />
			Keep the panel working on the IP address{' '}<span aria-hidden="true" class="onoff">{#if screen.wide}·{' '}{/if}{keepOn ? 'On' : 'Off'}</span>
		</label>
		<p class="hint" id="keep-h2">
			{#if flag}On, set by the server flag <code>--panel-keep-ip</code>. The switch can't be changed here. Remove the flag and restart ServerDock to change it.
			{:else if keepOn}The IP address still opens the panel and still accepts sign-in, with its self-signed certificate. Turn it off to send the IP address to the domain.
			{:else}Off: once the domain works, the IP address sends you to it and signing in there is switched off, except over an SSH tunnel. Turn it on if you want a way in that does not depend on the domain.{/if}
		</p>
	</section>
{/if}

<style>
	h2:focus {
		outline: none;
	}
	.dns {
		margin-top: 0;
		align-items: center;
	}
	.nomargin {
		margin: 0;
	}
	.result {
		margin: 0.75rem 0;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	/* The switch's state in words beside its label (the switch role already says it to a screen reader). */
	.onoff {
		font-weight: 400;
		color: var(--muted);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	@media (max-width: 56.24rem) {
		.chk:has(.onoff) {
			display: grid;
			grid-template-columns: auto minmax(0, 1fr);
			column-gap: 0.5rem;
		}
		.chk .onoff {
			grid-column: 2;
		}
	}
</style>
