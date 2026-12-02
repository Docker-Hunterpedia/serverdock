<script lang="ts">
	// Domain details (plan 0006 step 12, UI item 2): HTTPS, DNS, what this server serves, the
	// certificate and Remove. One status region (Alerts) says every result once; the page's
	// alert says a failure once; focus moves only to a failure summary. The page asks again
	// only while this domain is "Setting up" and the page is visible (DomainWatch).
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../../../../lib/DnsResult.svelte';
	import DomainMessage from '../../../../../../../lib/DomainMessage.svelte';
	import DomainState from '../../../../../../../lib/DomainState.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../../../../lib/api';
	import { DomainWatch } from '../../../../../../../lib/domainwatch.svelte';
	import {
		absoluteUTC,
		checkDomain,
		checkFailure,
		dnsAnnouncement,
		domainPath,
		domainsPath,
		rememberAddrs,
		retryAvailable,
		servesText,
		isPausedName,
		type DnsCheck,
		type Domain,
		type DomainChange
	} from '../../../../../../../lib/domains';
	import { domainNotice, takeDomainNotice } from '../../../../../../../lib/domainflow.svelte';
	import { getService, mutationMessage, servicePath, type Service } from '../../../../../../../lib/services';

	const project = $derived(page.params.project ?? '');
	const svcName = $derived(page.params.name ?? '');
	const domainName = $derived((page.params.domain ?? '').toLowerCase());
	const ref = $derived(`${project}/${svcName}`);

	const watch = new DomainWatch();
	let svc: Service | undefined = $state();
	let status = $state('');
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let stepVerb = 'Confirm';
	let busy = $state(false);
	let checked: DnsCheck | undefined = $state();
	let checking = $state(false);
	let testOn = $state(false);
	let testApplying = $state(false);
	let loadedFor = '';

	const d = $derived(watch.domains.find((x) => x.name === domainName));
	const notFound = $derived(!!watch.list && !d);
	const upload = $derived(d?.source === 'upload');
	const hasCert = $derived(!!d?.sha256);
	$effect(() => {
		// The switch shows what the server saved; a refused change goes back to it.
		testOn = d?.test_certs ?? false;
	});

	async function say(text: string) {
		error = null;
		links = [];
		status = '';
		await tick();
		status = text;
	}
	async function alert(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function fail(e: unknown, l: { id: string; text: string }[] = [], prefix = '') {
		if (e instanceof Cancelled) return say('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await alert(prefix + mutationMessage(e), l);
	}

	/** A poll's line goes to the status region only: it never clears an alert that is standing. */
	async function speak(text: string) {
		status = '';
		await tick();
		status = text;
	}
	watch.announce = (t) => void speak(t);
	// A failed first load focuses the alert; a failed poll never moves focus.
	let loadMsg: string | null = null;
	watch.fail = (m, focus) => {
		loadMsg = m;
		if (focus) void alert(m);
		else {
			status = '';
			error = m;
			links = [];
		}
	};
	watch.recovered = () => {
		const was = loadMsg;
		loadMsg = null;
		if (was === null || error !== was) return; // an action's alert stays
		error = null;
		links = [];
		void speak('Status is up to date.');
	};
	watch.onStopped = () => void speak('Not checking any more. This domain is still setting up. Use Refresh to check again.');
	onMount(() => setStepUpHandler(() => stepUp!.ask(stepWhy, stepVerb)));
	onDestroy(() => {
		watch.destroy();
		setStepUpHandler(undefined);
	});
	beforeNavigate(() => confirm?.close());
	$effect(() => {
		const key = `${ref}/${domainName}`;
		untrack(() => {
			if (key === loadedFor) return;
			loadedFor = key;
			watch.destroy();
			watch.only = domainName;
			watch.open(ref);
			checked = undefined;
			svc = undefined;
			getService(ref).then(
				(s) => (svc = s),
				() => {}
			);
			const n = takeDomainNotice();
			if (n) void say(n);
		});
	});

	// ---- actions ------------------------------------------------------------------

	async function retry() {
		if (!d || busy) return;
		busy = true;
		await say(`Trying again for ${d.name}…`);
		try {
			const out = await runAction<DomainChange>('domains.retry', { name: d.name });
			await watch.changed();
			await say(out.applied ? `Trying again for ${d.name}. It shows Setting up HTTPS until Let's Encrypt answers.` : out.notice || `Saved, but not applied yet for ${d.name}.`);
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function checkAgain() {
		if (!d || checking) return;
		checking = true;
		await say(`Checking DNS for ${d.name}…`);
		try {
			const r = await checkDomain(d.name);
			rememberAddrs(r);
			checked = r;
			await say(dnsAnnouncement(r));
		} catch (e) {
			status = '';
			if (e instanceof ApiError && e.status !== 401) await alert(checkFailure(e));
			else await fail(e);
		} finally {
			checking = false;
		}
	}

	async function toggleTest(e: Event) {
		if (!d || testApplying) return;
		const want = (e.currentTarget as HTMLInputElement).checked;
		const saved = d.test_certs ?? false;
		testApplying = true;
		testOn = want;
		await say(`Applying: test certificates ${want ? 'on' : 'off'} for ${d.name}…`);
		try {
			const out = await runAction<DomainChange>('domains.set_test_certs', { name: d.name, on: want });
			await watch.changed();
			await say(out.applied ? `Test certificates are ${want ? 'on' : 'off'} for ${d.name}.${want ? ' Browsers will warn.' : " ServerDock asks Let's Encrypt for a real certificate."}` : out.notice || `Saved, but not applied yet for ${d.name}.`);
		} catch (err) {
			testOn = saved; // the switch never stays wrong after a refusal
			if (err instanceof ApiError && err.status !== 401) {
				await alert(`Test certificates were not turned ${want ? 'on' : 'off'}. ${mutationMessage(err)} The switch is back to ${saved ? 'On' : 'Off'}.`, [{ id: 'test-switch', text: 'Go to Use test certificates' }]);
			} else await fail(err);
		} finally {
			testApplying = false;
		}
	}

	async function remove() {
		if (!d || busy) return;
		const name = d.name;
		const withKey = d.source === 'upload' && hasCert;
		const ok = await confirm?.ask({
			title: withKey ? `Remove ${name} and its uploaded certificate?` : `Remove ${name}?`,
			lines: withKey
				? [`Visitors can no longer reach ${svcName} at ${name}. The uploaded certificate and its private key are deleted and cannot be recovered. You would need the key file again to add this domain back with it.`, 'You will be asked for a fresh code from your authenticator app.']
				: [`Visitors can no longer reach ${svcName} at ${name}. ${d.source === 'upload' ? 'No certificate was uploaded, so none is deleted.' : 'ServerDock keeps the stored certificate, so adding the domain again reuses it.'} The proxy loads the new configuration once.`],
			confirm: `Remove ${name}`,
			danger: true
		});
		if (!ok) return;
		busy = true;
		await say(`Removing ${name}…`);
		stepWhy = `to remove ${name}${withKey ? ' and delete its certificate key' : ''}`;
		stepVerb = `Remove ${name}`;
		try {
			const out = await withStepUp(() => runAction<DomainChange>('domains.remove', { name }));
			domainNotice.message = out.applied ? `${name} was removed.` : `${name} was removed. ${out.notice ?? ''}`.trim();
			await goto(domainsPath(ref));
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function useAutomatic() {
		if (!d || busy) return;
		const name = d.name;
		const withKey = hasCert;
		const ok = await confirm?.ask({
			title: `Switch ${name} to automatic HTTPS?`,
			lines: [
				`ServerDock will ${withKey ? 'delete the uploaded certificate and its private key, and ' : ''}ask Let's Encrypt for a free certificate for ${name}. Until it arrives, visitors see a certificate warning.`,
				...(withKey ? ['The uploaded key cannot be recovered. You will be asked for a fresh code from your authenticator app.'] : [])
			],
			confirm: `Switch ${name} to automatic`,
			danger: withKey
		});
		if (!ok) return;
		busy = true;
		await say(`Switching ${name} to automatic HTTPS…`);
		stepWhy = `to switch ${name} to automatic HTTPS and delete its certificate key`;
		stepVerb = `Switch ${name} to automatic`;
		try {
			const out = await withStepUp(() => runAction<DomainChange>('domains.use_automatic', { name }));
			await watch.changed();
			await say(out.applied ? `${name} now uses automatic HTTPS. It shows Setting up HTTPS until Let's Encrypt answers.` : out.notice || `Saved, but not applied yet for ${name}.`);
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	const rows = $derived(
		d
			? ([
					['Source', d.source === 'upload' ? 'Uploaded by you' : d.state === 'test' ? "Automatic (Let's Encrypt staging, test)" : "Automatic (Let's Encrypt)"],
					['Issuer', d.issuer ?? ''],
					['Valid from', d.not_before ? absoluteUTC(d.not_before) : ''],
					['Expires', d.not_after ? absoluteUTC(d.not_after) : ''],
					['SHA-256', d.sha256 ?? '']
				] as [string, string][]).filter((r) => r[1])
			: []
	);
</script>

<svelte:head>
	<title>{domainName} · Domains · {svcName} · {project} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />

{#if notFound}
	<PageHeading>Domain not found</PageHeading>
	<p>There is no domain <code>{domainName}</code> on <code>{ref}</code>. It may have been removed.</p>
	<p><a class="button" href={domainsPath(ref)}>Back to Domains</a></p>
{:else}
	<PageHeading>{d?.unicode || domainName} {#if d}<span class="state"><DomainState domain={d} /></span>{/if}</PageHeading>
	<p class="note"><a href="/services">Services</a> / {project} / <a href={servicePath({ project, name: svcName })}>{svcName}</a> / <a href={domainsPath(ref)}>Domains</a> / {domainName}</p>

	<Alerts error={error} {links} {status} bind:this={alerts} />

	{#if !d}
		{#if watch.loadError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load this domain. <a href={domainPath(ref, domainName)} data-sveltekit-reload>Reload the page</a> to try again.</p>
		{:else}
			<p class="note">Loading the domain…</p>
		{/if}
	{:else}
		{#if watch.loadError}
			<p class="note" data-testid="domains-unknown"><span aria-hidden="true">◌</span> Status unknown: could not check again. What is shown may be out of date.</p>
		{:else if watch.stopped}
			<p class="note" data-testid="polling-stopped">Not checking any more. This domain is still setting up, so what is shown may be out of date.</p>
		{/if}
		{#if watch.stopped || watch.loadError}
			<div class="toolbar"><button type="button" onclick={() => watch.refresh(true)}>Refresh</button></div>
		{/if}

		<section aria-labelledby="https-h" class="block">
			<h2 id="https-h" tabindex="-1" data-subpage>HTTPS</h2>
			<p class="big"><DomainState domain={d} /></p>
			{#if d.message}<DomainMessage message={d.message} />{/if}
			{#if d.detail}<p class="hint">From the certificate authority: {d.detail}</p>{/if}
			<dl class="kv">
				<dt>State</dt><dd><DomainState domain={d} /></dd>
				{#each rows as [k, v] (k)}
					<dt>{k}</dt><dd>{#if k === 'SHA-256'}<code class="hash">{v}</code>{:else}{v}{/if}</dd>
				{/each}
				{#if d.paused_until}<dt>Tries again</dt><dd>{absoluteUTC(d.paused_until)}</dd>{/if}
			</dl>

			{#if isPausedName(d)}
				{#if retryAvailable(d)}
					<div class="actions"><button type="button" onclick={retry} aria-disabled={busy ? 'true' : undefined} aria-describedby={d.code === 'acme_identifier_paused' ? 'retry-h' : undefined}>Try again now<span class="sr"> for {d.name}</span></button></div>
					{#if d.code === 'acme_identifier_paused'}<p id="retry-h" class="hint">Press this after unpausing the name at Let's Encrypt.</p>{/if}
				{:else if d.retry_available_at}
					<div class="actions"><button type="button" aria-disabled="true" aria-describedby="retry-h">Try again now<span class="sr"> for {d.name}</span></button></div>
					<p id="retry-h" class="hint">Available from {absoluteUTC(d.retry_available_at)}.</p>
				{/if}
			{/if}

			{#if !upload}
				<div class="sw">
					<label class="chk">
						<input type="checkbox" role="switch" id="test-switch" checked={testOn} aria-disabled={testApplying ? 'true' : undefined} aria-describedby="test-switch-h" onchange={toggleTest} onclick={(e) => { if (testApplying) e.preventDefault(); }} />
						Use test certificates <span aria-hidden="true" class="onoff">: {testOn ? 'On' : 'Off'}</span>
						{#if testApplying}<span class="applying">Applying…</span>{/if}
					</label>
				</div>
				<p class="hint" id="test-switch-h">
					{#if testOn}While on, browsers warn about this domain. Turning it off asks Let's Encrypt for a real certificate: two proxy loads, a few minutes.{:else}While on, browsers warn about this domain. Turn it off when you are done testing; ServerDock then asks Let's Encrypt for a real certificate.{/if}
				</p>
			{/if}
		</section>

		<section aria-labelledby="dns-h" class="block">
			<h2 id="dns-h" tabindex="-1">DNS</h2>
			{#if checked}
				<p class="hint">Checked at {absoluteUTC(checked.checked_at)}. A lookup is only made when you press Check again.</p>
				<DnsResult result={checked} />
			{:else if d.dns}
				<p class="hint">Checked at {absoluteUTC(d.dns.checked_at)}. A lookup is only made when you press Check again.</p>
				<DomainMessage message={d.dns.message} />
			{:else}
				<p class="hint">Not checked yet. A lookup is only made when you press Check again.</p>
			{/if}
			<div class="actions tight"><button type="button" onclick={checkAgain} aria-disabled={checking ? 'true' : undefined}>Check again<span class="sr"> for {d.name}</span></button></div>
		</section>

		<section aria-labelledby="serves-h" class="block">
			<h2 id="serves-h" tabindex="-1">What this server serves</h2>
			<p>{servesText(d, svc?.active_deploy, svcName)}</p>
		</section>

		<section aria-labelledby="cert-h" class="block">
			<h2 id="cert-h" tabindex="-1">Certificate</h2>
			{#if upload}
				<div class="actions tight">
					<a class="button" href="{domainPath(ref, d.name)}/certificate">{hasCert ? 'Replace certificate' : 'Upload certificate'}<span class="sr"> for {d.name}</span></a>
					<button type="button" onclick={useAutomatic} aria-disabled={busy ? 'true' : undefined}>Switch {d.name} to automatic HTTPS</button>
				</div>
			{:else}
				<div class="actions tight"><a class="button" href="{domainPath(ref, d.name)}/certificate">Upload my own certificate<span class="sr"> for {d.name}</span></a></div>
				<p class="hint">Uses a certificate you provide, for example a Cloudflare Origin certificate, instead of Let's Encrypt.</p>
			{/if}
		</section>

		<section aria-labelledby="remove-h" class="block danger">
			<h2 id="remove-h" tabindex="-1">Remove domain</h2>
			<p>Visitors can no longer reach <strong>{svcName}</strong> at {d.name}. {upload ? (hasCert ? 'The uploaded certificate and its private key are deleted.' : '') : 'ServerDock keeps the stored certificate, so adding the domain again reuses it.'}</p>
			<button type="button" class="danger-confirm" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Remove {d.name}</button>
		</section>
	{/if}
{/if}

<style>
	.tight {
		margin-top: 0;
	}
	.state {
		font-size: 1rem;
		margin-left: 0.5rem;
	}
	.block {
		margin: 0 0 1.5rem;
		max-width: 48rem;
	}
	.block h2 {
		margin-bottom: 0.5rem;
	}
	.big {
		margin: 0 0 0.75rem;
		font-weight: 600;
	}
	.kv {
		display: grid;
		grid-template-columns: minmax(7rem, 11rem) 1fr;
		gap: 0.25rem 1rem;
		margin: 0 0 1rem;
	}
	.kv dt {
		font-weight: 600;
	}
	.kv dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.hash {
		word-break: break-all;
	}
	.sw {
		margin-top: 0.5rem;
	}
	.chk {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.onoff {
		font-weight: 700;
	}
	.applying {
		font-weight: 400;
	}
	.danger {
		border-top: 2px solid var(--border);
		padding-top: 1rem;
	}
</style>
