<script lang="ts">
	// Domain details (plan 0006 step 12, UI item 2): HTTPS, DNS, what this server serves, the
	// certificate and Remove. One status region (Alerts) says every result once; the page's
	// alert says a failure once; focus moves only to a failure summary. The page asks again
	// only while this domain is "Setting up" and the page is visible (DomainWatch).
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../../../../lib/DnsResult.svelte';
	import DomainMessage from '../../../../../../../lib/DomainMessage.svelte';
	import DomainState from '../../../../../../../lib/DomainState.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../../../../lib/api';
	import { isAdmin } from '../../../../../../../lib/me.svelte';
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

	// A member reads the domain's state; everything that changes it is an administrator's.
	const may = isAdmin();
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
		const stored = d.source === 'upload' ? d.certificate_name : undefined;
		const ok = await confirm?.ask({
			title: `Remove ${name}?`,
			lines: [`Visitors can no longer reach ${svcName} at ${name}. ${d.source === 'upload' ? (stored ? `The stored certificate ${stored} stays in Settings › Certificates.` : 'No certificate was chosen, so none is kept.') : 'ServerDock keeps the stored certificate, so adding the domain again reuses it.'} The proxy loads the new configuration once.`],
			confirm: `Remove ${name}`,
			danger: true
		});
		if (!ok) return;
		busy = true;
		await say(`Removing ${name}…`);
		stepWhy = `to remove ${name}`;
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

	// ---- send this domain's visitors to another one (plan 0037) ----
	let target = $state('');
	let permanent = $state(false);
	$effect(() => {
		target = d?.redirect_to ?? '';
		permanent = d?.redirect_permanent ?? false;
	});
	/** The domains it can go to: the service's others that show the app themselves. */
	const others = $derived((svc?.domains ?? []).filter((x) => x.name !== domainName && !x.redirect_to).map((x) => x.name));
	async function redirect(e: SubmitEvent) {
		e.preventDefault();
		if (!d || busy) return;
		const { name } = d;
		const to = target;
		busy = true;
		await say('Saving…');
		try {
			const out = await runAction<DomainChange>('domains.set_redirect', { name, to, ...(to ? { permanent } : {}) });
			await watch.changed();
			await say(!out.applied ? out.notice || `Saved, but not applied yet for ${name}.` : to ? `${name} now sends visitors to ${to}.` : `${name} shows the app.`);
		} catch (err) {
			await fail(err);
		} finally {
			busy = false;
		}
	}

	async function useAutomatic() {
		if (!d || busy) return;
		const name = d.name;
		const stored = d.certificate_name;
		const ok = await confirm?.ask({
			title: `Switch ${name} to automatic HTTPS?`,
			lines: [
				`ServerDock will ask Let's Encrypt for a free certificate for ${name}. Until it arrives, visitors see a certificate warning.`,
				...(stored ? [`The stored certificate ${stored} is kept in Settings › Certificates, for other domains to use.`] : []),
				'You will be asked for a fresh code from your authenticator app.'
			],
			confirm: `Switch ${name} to automatic`
		});
		if (!ok) return;
		busy = true;
		await say(`Switching ${name} to automatic HTTPS…`);
		stepWhy = `to switch ${name} to automatic HTTPS`;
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
					['Source', d.source === 'upload' ? (d.certificate_name ? `Stored certificate ${d.certificate_name}` : 'A stored certificate (none chosen yet)') : d.state === 'test' ? "Automatic (Let's Encrypt staging, test)" : "Automatic (Let's Encrypt)"],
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
	<nav aria-label="Breadcrumb">
		<ol class="crumbs" role="list">
			<li><a href="/services">Services</a></li>
			<li>{project}</li>
			<li><a href={servicePath({ project, name: svcName })}>{svcName}</a></li>
			<li><a href={domainsPath(ref)}>Domains</a></li>
			<li><span aria-current="page">{domainName}</span></li>
		</ol>
	</nav>
	<div class="head">
		<div>
			<PageHeading>{d?.unicode || domainName} {#if d}<DomainState domain={d} badge />{/if}</PageHeading>
		</div>
	</div>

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

		<div class="row">
			<Card id="https" title="HTTPS" subpage>
				{#if d.message}<DomainMessage message={d.message} />{/if}
				{#if d.detail}<p class="hint">From the certificate authority: {d.detail}</p>{/if}
				<dl class="kv">
					<dt>State</dt><dd><DomainState domain={d} /></dd>
					{#each rows as [k, v] (k)}
						<dt>{k}</dt><dd>{#if k === 'SHA-256'}<code class="hash">{v}</code>{:else}{v}{/if}</dd>
					{/each}
					{#if d.paused_until}<dt>Tries again</dt><dd>{absoluteUTC(d.paused_until)}</dd>{/if}
				</dl>

				{#if isPausedName(d) && may}
					{#if retryAvailable(d)}
						<div class="actions"><button type="button" onclick={retry} aria-disabled={busy ? 'true' : undefined} aria-describedby={d.code === 'acme_identifier_paused' ? 'retry-h' : undefined}>Try again now<span class="sr"> for {d.name}</span></button></div>
						{#if d.code === 'acme_identifier_paused'}<p id="retry-h" class="hint">Press this after unpausing the name at Let's Encrypt.</p>{/if}
					{:else if d.retry_available_at}
						<div class="actions"><button type="button" aria-disabled="true" aria-describedby="retry-h">Try again now<span class="sr"> for {d.name}</span></button></div>
						<p id="retry-h" class="hint">Available from {absoluteUTC(d.retry_available_at)}.</p>
					{/if}
				{/if}

				{#if !upload && may}
					<div class="sw">
						<label class="chk">
							<input type="checkbox" role="switch" id="test-switch" checked={testOn} aria-disabled={testApplying ? 'true' : undefined} aria-describedby="test-switch-h" onchange={toggleTest} onclick={(e) => { if (testApplying) e.preventDefault(); }} />
							<span>Use test certificates<span aria-hidden="true">: {testOn ? 'On' : 'Off'}</span>{#if testApplying}{' '}<span>Applying…</span>{/if}</span>
						</label>
					</div>
					<p class="hint" id="test-switch-h">
						{#if testOn}While on, browsers warn about this domain. Turning it off asks Let's Encrypt for a real certificate: two proxy loads, a few minutes.{:else}While on, browsers warn about this domain. Turn it off when you are done testing; ServerDock then asks Let's Encrypt for a real certificate.{/if}
					</p>
				{/if}
			</Card>

			<Card id="dns" title="DNS">
				{#snippet actions()}{#if may}<button type="button" onclick={checkAgain} aria-disabled={checking ? 'true' : undefined}>Check again<span class="sr"> for {d.name}</span></button>{/if}{/snippet}
				{#if checked}
					<p class="hint">Checked at {absoluteUTC(checked.checked_at)}. A lookup is only made when you press Check again.</p>
					<DnsResult result={checked} />
				{:else if d.dns}
					<p class="hint">Checked at {absoluteUTC(d.dns.checked_at)}.{may ? ' A lookup is only made when you press Check again.' : ''}</p>
					<DomainMessage message={d.dns.message} />
				{:else}
					<p class="hint">Not checked yet.{may ? ' A lookup is only made when you press Check again.' : ''}</p>
				{/if}
			</Card>
		</div>

		<div class="stack">
			<Card id="serves" title="What this server serves" landmark={false}>
				<div class="cardtext"><p>{d.redirect_to ? `Nothing itself: it sends every visitor to ${d.redirect_to}, with the same path.` : servesText(d, svc?.active_deploy, svcName)}</p></div>
				{#if may && (d.redirect_to || others.length)}
					<form novalidate onsubmit={redirect}>
						<div class="field">
							<label for="redirect-to">Visitors of this domain</label>
							<select id="redirect-to" bind:value={target}>
								<option value="">see the app</option>
								{#each others as o (o)}<option value={o}>go to {o}</option>{/each}
							</select>
						</div>
						{#if target}
							<label class="chk"><input type="checkbox" bind:checked={permanent} /> Permanent</label>
							<p class="hint">Browsers and search engines remember a permanent redirect, even after you change it here.</p>
						{/if}
						<div class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Save</button></div>
					</form>
				{/if}
			</Card>
		</div>

		{#if may}
		<div class="stack">
			<Card id="cert" title="Certificate" landmark={false}>
				{#if upload}
					<div class="acts">
						<a class="button" href="{domainPath(ref, d.name)}/certificate">Choose the certificate<span class="sr"> for {d.name}</span></a>
						<button type="button" onclick={useAutomatic} aria-disabled={busy ? 'true' : undefined}>Switch {d.name} to automatic HTTPS</button>
					</div>
				{:else}
					<div class="acts"><a class="button" href="{domainPath(ref, d.name)}/certificate">Use my own certificate<span class="sr"> for {d.name}</span></a></div>
					<p class="hint cardtext">Uses a stored certificate you provide, for example a Cloudflare Origin certificate, instead of Let's Encrypt.</p>
				{/if}
			</Card>
		</div>

		<div class="stack">
			<Card id="remove" title="Remove domain" landmark={false}>
				<div class="cardtext">
					<p>Visitors can no longer reach <strong>{svcName}</strong> at {d.name}. {upload ? (d.certificate_name ? `The stored certificate ${d.certificate_name} is kept.` : '') : 'ServerDock keeps the stored certificate, so adding the domain again reuses it.'}</p>
				</div>
				<div class="actions"><button type="button" class="danger-confirm" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Remove {d.name}</button></div>
			</Card>
		</div>
		{:else}
			<p class="note">Changing or removing this domain needs an administrator.</p>
		{/if}
	{/if}
{/if}

<style>
	.sw {
		margin-top: 0.5rem;
	}
	.hash {
		overflow-wrap: anywhere;
	}
</style>
