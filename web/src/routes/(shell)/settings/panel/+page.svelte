<script lang="ts">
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
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import SettingsNav from '../../../../lib/SettingsNav.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../lib/api';
	import { pollDelay } from '../../../../lib/domainwatch.svelte';
	import { checkDomain, checkFailure, dnsAnnouncement, panelStatus, recordsHint, rememberAddrs, type DnsCheck, type KeepIPSet, type PanelSet, type PanelStatus } from '../../../../lib/domains';
	import { mutationMessage } from '../../../../lib/services';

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
	let stopped = $state(false);
	let keepOn = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let stepVerb = 'Confirm';
	let timer: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;
	let since = Date.now();
	let visible = true;
	let destroyed = false;
	let sayTrusted = '';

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
		await stop(prefix + mutationMessage(e));
	}

	async function load(announce: boolean) {
		clear();
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await panelStatus(c.signal);
			if (c !== ctrl || destroyed) return;
			const was = st;
			st = out;
			keepOn = out.keep_ip;
			if (announce && was && !was.trusted && out.trusted && out.domain) await say(`${out.domain} now has a trusted certificate.`);
			else if (announce && was && was.state !== out.state && out.domain) await say(`${out.domain}: ${out.message ? out.message.heading.replace(/^\S+\s+/, '') : out.state}.`);
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof DOMException && e.name === 'AbortError') return;
			await fail(e, 'Could not load the panel address. ');
			return;
		}
		schedule();
	}
	function clear() {
		if (timer !== undefined) clearTimeout(timer);
		timer = undefined;
	}
	function schedule() {
		clear();
		if (destroyed || !visible || !settingUp) return;
		const w = pollDelay(Date.now() - since);
		if (w === undefined) {
			stopped = true;
			return;
		}
		timer = setTimeout(() => void load(true), w);
	}
	function restart() {
		since = Date.now();
		stopped = false;
		return load(false);
	}
	function onVis() {
		const v = document.visibilityState !== 'hidden';
		if (v === visible) return;
		visible = v;
		if (!v) {
			clear();
			ctrl?.abort();
		} else if (settingUp && !stopped) void load(true);
	}

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepWhy, stepVerb));
		document.addEventListener('visibilitychange', onVis);
		visible = document.visibilityState !== 'hidden';
		void load(false);
	});
	onDestroy(() => {
		destroyed = true;
		clear();
		ctrl?.abort();
		setStepUpHandler(undefined);
		if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVis);
	});
	beforeNavigate(() => confirm?.close());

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
			await restart();
			await say(out.applied ? `Saved. ServerDock is getting a certificate for ${n}. The IP address keeps working until it arrives.` : `Saved. ${out.notice ?? ''}`.trim());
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
			lines: [`The panel is only reachable at https://${location.hostname === n ? 'the IP address of this server' : here} again, with its self-signed certificate. Signing in on the IP address works again. ServerDock keeps the stored certificate for ${n}.`, 'You will be asked for a fresh code from your authenticator app.'],
			confirm: `Stop using ${n}`,
			danger: true
		});
		if (!ok) return;
		busy = true;
		await say(`Clearing the panel domain…`);
		stepWhy = `to stop using ${n} as the panel address`;
		stepVerb = `Stop using ${n}`;
		try {
			await withStepUp(() => runAction<PanelSet>('panel.set_domain', {}));
			editing = false;
			await load(false);
			await say(`The panel no longer uses ${n}.`);
		} catch (err) {
			await fail(err, 'The panel domain was not changed: ');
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
		stepWhy = want ? 'to keep the panel working on the IP address' : 'to turn off keeping the panel on the IP address';
		stepVerb = want ? 'Keep the IP address working' : 'Turn off IP address access';
		await say('Applying…');
		try {
			const out = await withStepUp(() => runAction<KeepIPSet>('panel.set_keep_ip', { on: want }));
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

<svelte:head>
	<title>Panel address · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />

<SettingsNav current="panel" />
<PageHeading>Panel address</PageHeading>

<Alerts {error} {links} {status} bind:this={alerts} />

{#if !st}
	{#if !error}<p class="note">Loading…</p>{/if}
{:else}
	{#if st.config_error}<DomainMessage message={{ code: 'proxy_config_failed', heading: '▲ Proxy configuration not applied', happened: `The proxy couldn't apply the latest configuration: ${st.config_error}. Apps keep serving with the previous configuration; new domains and changes wait.`, todo: 'Fix the cause, then press Try again.' }} />{/if}
	<section aria-labelledby="access-h" class="block">
		<h2 id="access-h">Current access</h2>
		<p>{access}</p>
		{#if st.trusted && st.domain && !onDomain}
			<p><a href="https://{st.domain}">Open the panel at https://{st.domain}</a></p>
		{/if}
	</section>

	<section aria-labelledby="panel-domain-h" class="block">
		<h2 id="panel-domain-h" tabindex="-1">Panel domain</h2>
		{#if setUp}
			<dl class="kv">
				<dt>Domain</dt><dd>{st.unicode || st.domain}</dd>
				<dt>HTTPS</dt><dd><DomainState domain={{ state: st.state ?? 'unknown', code: st.code, message: st.message }} /></dd>
			</dl>
			{#if st.message && st.state !== 'secure'}<DomainMessage message={st.message} />{/if}
			{#if st.no_roots}<p class="hint"><span aria-hidden="true">◌</span> This server has no system CA certificates, so ServerDock can't confirm the certificate is trusted.</p>{/if}
			{#if stopped}
				<p class="note" data-testid="polling-stopped">Not checking any more. The domain is still setting up, so this may be out of date.</p>
				<div class="actions"><button type="button" onclick={restart}>Refresh</button></div>
			{/if}
			{#if !showForm}
				<div class="actions">
					{#if !trusted}<button type="button" onclick={checkDns} aria-disabled={checking ? 'true' : undefined}>Check DNS</button>{/if}
					<button type="button" onclick={() => { editing = true; domain = st?.domain ?? ''; result = undefined; }}>Change panel domain</button>
					<button type="button" onclick={clearDomain} aria-disabled={busy ? 'true' : undefined}>Clear panel domain</button>
				</div>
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
					hint="A name for this panel, for example panel.example.com. Point it at this server first: {recordsHint()}. It must not be the name of an app domain."
				/>
				<div class="actions dns">
					<button type="button" onclick={checkDns} aria-disabled={checking ? 'true' : undefined} aria-describedby="check-h panel-result">Check DNS</button>
					<span class="hint nomargin" id="check-h">Checking is optional; you can save without it.</span>
				</div>
				<div id="panel-result" class="result">{#if result}<DnsResult {result} extra={result.code === 'dns_cloudflare' ? 'For the panel: we advise against this. Cloudflare can see everything you do here, including sign-in codes. Use a name that points straight to this server. You can still save.' : ''} />{/if}</div>
				<p class="banner"><strong>Before you save.</strong> Your first visit to the domain needs a new sign-in, because sign-in sessions belong to one address. Once the domain works, signing in on the IP address is switched off, except over an SSH tunnel.</p>
				<div class="actions">
					<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save panel domain</button>
					{#if setUp}<button type="button" onclick={() => { editing = false; result = undefined; domainError = ''; }}>Cancel</button>{/if}
				</div>
			</form>
		{/if}
	</section>

	<section aria-labelledby="keep-h" class="block">
		<h2 id="keep-h">Keep the panel working on the IP address</h2>
		<label class="chk">
			<input type="checkbox" role="switch" id="keep-switch" checked={keepOn} aria-disabled={flag || busy ? 'true' : undefined} aria-describedby="keep-h2" onchange={toggleKeep} onclick={(e) => { if (flag) e.preventDefault(); }} />
			Keep the panel working on the IP address <span aria-hidden="true" class="onoff">: {keepOn ? 'On' : 'Off'}{flag ? ' (set by the server flag)' : ''}</span>
		</label>
		<p class="hint" id="keep-h2">
			{#if flag}On, set by the server flag <code>--panel-keep-ip</code>. The switch can't be changed here. Remove the flag and restart ServerDock to change it.
			{:else if keepOn}The IP address still opens the panel and still accepts sign-in, with its self-signed certificate. Turn it off to send the IP address to the domain.
			{:else}Off: once the domain works, the IP address sends you to it and signing in there is switched off, except over an SSH tunnel. Turn it on if you want a way in that does not depend on the domain. Needs a fresh code.{/if}
		</p>
	</section>
{/if}

<style>
	.block {
		margin: 0 0 1.5rem;
		max-width: 44rem;
	}
	h2:focus {
		outline: none;
	}
	.kv {
		display: grid;
		grid-template-columns: minmax(7rem, 11rem) 1fr;
		gap: 0.25rem 1rem;
		margin: 0 0 0.75rem;
	}
	.kv dt {
		font-weight: 600;
	}
	.kv dd {
		margin: 0;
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
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
</style>
