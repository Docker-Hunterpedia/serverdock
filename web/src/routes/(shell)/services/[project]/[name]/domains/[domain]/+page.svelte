<script lang="ts">
	import ActionRow from '../../../../../../../lib/ActionRow.svelte';
	import Empty from '../../../../../../../lib/Empty.svelte';
	import RefreshButton from '../../../../../../../lib/RefreshButton.svelte';
	// Domain details (plan 0006 step 12, UI item 2): HTTPS, DNS, what this server serves, the
	// certificate and Remove. One status region (Alerts) says every result once; the page's
	// alert says a failure once; focus moves only to a failure summary. The page asks again
	// only while this domain is "Setting up" and the page is visible (DomainWatch).
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../../../../lib/DnsResult.svelte';
	import DomainMessage from '../../../../../../../lib/DomainMessage.svelte';
	import DomainState from '../../../../../../../lib/DomainState.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import RecordList from '../../../../../../../lib/RecordList.svelte';
	import RecordResult from '../../../../../../../lib/RecordResult.svelte';
	import RouteCard from '../../../../../../../lib/RouteCard.svelte';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, signedOutReason } from '../../../../../../../lib/api';
	import { isAdmin } from '../../../../../../../lib/me.svelte';
	import { DomainWatch } from '../../../../../../../lib/domainwatch.svelte';
	import {
		listDomains,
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
	import { acceptingNames, addressEntered, addressPlace, DNS_CHECK_STAYS, namesQuestion, wildcardBase, DEEP_NAME, deepName, FIXABLE, listZones, proxyWarnings, enrolled, removalLines, type RecordResultOut, type Schemas, type Zones } from '../../../../../../../lib/dns';
	import { domainNotice, takeDomainNotice, takeRecordResult } from '../../../../../../../lib/domainflow.svelte';
	import { privateName, REVOKE_BEFORE, REVOKE_BOLD } from '../../../../../../../lib/internalca';
	import { getService, notDone, servicePath, type Service } from '../../../../../../../lib/services';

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
	let busy = $state(false);
	let checked: DnsCheck | undefined = $state();
	let checking = $state(false);
	let testOn = $state(false);
	let testApplying = $state(false);
	let loadedFor = '';
	/** What the last change did to the records, and what else the server said about it. */
	let result: RecordResultOut | undefined = $state();
	let warnings: string[] = $state([]);
	/** The stored zones and server addresses (an administrator's page only): the SSL mode a proxy warning names, and whether a record can be made. */
	let dnsInfo: Zones | undefined = $state();

	const d = $derived(watch.domains.find((x) => x.name === domainName));
	const notFound = $derived(!!watch.list && !d);
	const upload = $derived(d?.source === 'upload');
	// A private name (plan 0046 G): no public certificate, DNS record, proxy or tunnel.
	const priv = $derived(privateName(domainName));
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
		await alert(notDone(prefix, e), l);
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
	onDestroy(() => {
		watch.destroy();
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
			result = takeRecordResult();
			warnings = [];
			if (may)
				listZones().then(
					(z) => (dnsInfo = z),
					() => {}
				);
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

	const dnsCode = $derived(checked?.code ?? d?.dns?.code ?? '');
	const fixable = $derived(!!d?.zone && !d.via && (FIXABLE.includes(dnsCode) || (d.records ?? []).some((r) => r.state === 'missing' || r.state === 'creating')));

	/** The app's server has no public address entered, so making or fixing its record would only fail. */
	const noAddress = $derived(!!svc && !!dnsInfo && !addressEntered(dnsInfo, enrolled(svc.server)));

	/** A result, said and focused: the button that asked may be gone. */
	async function done(t: string) {
		await say(t);
		await tick();
		alerts?.focusStatus();
	}

	async function fixRecords() {
		if (!d?.zone || busy) return;
		const { name, zone } = d;
		const own = !!d.records?.length;
		const ok = await confirm?.ask({
			title: own ? `Fix the DNS records of ${name}?` : `Create the DNS record of ${name}?`,
			lines: [`ServerDock ${own ? 'creates or corrects its own' : 'creates'} A and AAAA records of ${name} in the zone ${zone}, with the address entered for the server. Records it did not make are not changed.`],
			confirm: own ? 'Fix it' : 'Create record'
		});
		if (!ok) return;
		busy = true;
		result = undefined;
		warnings = [];
		await say(`Asking Cloudflare about the records of ${name}…`);
		try {
			const out = await runAction<Schemas['DomainsDnsFixOutput']>('domains.dns_fix', { name }, giveUpAfter(60_000));
			result = out.record_result;
			if (out.check) checked = out.check;
			await watch.changed();
			await done(out.record_result.done ? `The DNS records of ${name} are right.` : `The DNS records of ${name} were not all changed: see below.`);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') await watch.changed();
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function setProxied(on: boolean) {
		if (!d || busy) return;
		const { name, zone } = d;
		const own = !!d.records?.length;
		const deep = on && !!zone && deepName(name, zone);
		const verb = on ? (zone ? "Turn on Cloudflare's proxy" : 'Mark as proxied') : zone ? "Turn off Cloudflare's proxy" : 'Remove the proxied mark';
		const server = enrolled(svc?.server);
		const byDns = !!zone && !server && d.source !== 'upload';
		// On another server a DNS check is a choice of its own, because of what it lets that server do.
		const offerDns = on && !!zone && !!server && d.source !== 'upload';
		const lines = on
			? [
					zone && own ? `ServerDock marks ${name} as proxied and then switches its own DNS record to proxied.` : `ServerDock only marks ${name} as proxied. It changes no DNS record, and first looks up that DNS answers with Cloudflare's addresses.`,
					...proxyWarnings(dnsInfo?.zones.find((z) => z.zone === zone), byDns, absoluteUTC)
				]
			: [zone && own ? `ServerDock switches its own DNS record of ${name} to DNS only, then removes the mark.` : `ServerDock only removes the mark. Turn the proxy off in Cloudflare as well.`, `The certificate of ${name} is checked over HTTP again.`];
		const ok = await confirm?.ask({
			title: `${verb} for ${name}?`,
			lines: [...lines],
			warnings: deep ? [`${DEEP_NAME} By going on you accept that.`] : [],
			confirm: deep ? `${verb} and accept the warning` : verb,
			...(offerDns ? { check: { label: `Get the certificate by a DNS check on ${server}`, hint: `${server} can then get certificates for ${name} and every name below it. ${DNS_CHECK_STAYS(server)}` } } : {})
		});
		if (!ok) return;
		const dns01 = offerDns && !!confirm?.checked();
		busy = true;
		result = undefined;
		warnings = [];
		await say('Saving…');
		try {
			const out = await acceptingNames(
				(accept) => runAction<Schemas['DomainsDnsSetOutput']>('domains.dns_set', { name, proxied: on, ...(dns01 ? { dns01: true } : {}), ...(deep ? { accept_deep_name: true } : {}), ...accept }, giveUpAfter(60_000)),
				async (names) => !!(await confirm?.ask(namesQuestion(names, `Accept and ${verb.toLowerCase()}`)))
			);
			result = out.record_result ?? undefined;
			warnings = [...(out.warnings ?? []), ...(!out.applied && out.notice ? [out.notice] : [])];
			await watch.changed();
			const rest = result && !result.done ? ' Not everything changed: see below.' : '';
			await done((on ? `${name} is marked as proxied.` : `${name} is no longer marked as proxied.`) + rest);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') await watch.changed();
			await fail(e);
		} finally {
			busy = false;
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
				await alert(`${notDone(`Test certificates were not turned ${want ? 'on' : 'off'}. `, err)} The switch is back to ${saved ? 'On' : 'Off'}.`, [{ id: 'test-switch', text: 'Go to Use test certificates' }]);
			} else await fail(err);
		} finally {
			testApplying = false;
		}
	}

	async function remove() {
		if (!d || busy) return;
		const name = d.name;
		const stored = d.source === 'upload' ? d.certificate_name : undefined;
		// An exact name below a wildcard does not stop being served: its visitors go to the wildcard's app.
		let wild: Domain | undefined;
		if (!wildcardBase(name)) {
			busy = true;
			const parent = `*.${name.slice(name.indexOf('.') + 1)}`;
			wild = await listDomains().then(
				(l) => l.domains.find((x) => x.name === parent),
				() => undefined
			);
			busy = false;
		}
		const server = enrolled(svc?.server);
		// A key made on the app's server stays there (plan 0046 D): no one removes it with the domain.
		const at = server ?? 'this server';
		const own = !d.site_certificate
			? []
			: d.site_certificate.internal_ca
				? [`${at} keeps a working key and certificate until the certificate ends. ${REVOKE_BEFORE}${REVOKE_BOLD}.`]
				: [d.site_certificate.installed ? `${at} keeps a working key and certificate until the certificate ends. If the server was taken over, revoke the certificate at your own authority.` : `${at} keeps the key it made for your own authority. If the server was taken over, revoke at your own authority any certificate you had signed for it.`];
		const ok = await confirm?.ask({
			title: `Remove ${name}?`,
			lines: [...(wild ? [`After that, visitors of ${name}, their cookies included, reach ${wild.service} through ${wild.name}.`] : []), ...(d.challenge === 'dns' && server ? [DNS_CHECK_STAYS(server)] : []), `Visitors can no longer reach ${svcName} at ${name}.${d.source === 'upload' ? (stored ? ` The stored certificate ${stored} stays in Settings › Certificates.` : d.site_certificate ? '' : ' No certificate was chosen, so none is kept.') : ' ServerDock keeps the stored certificate, so adding the domain again reuses it.'} The proxy loads the new configuration once.`, ...own],
			confirm: `Remove ${name}`,
			danger: true,
			...(d.records?.length
				? { warnings: [...removalLines(d.records), 'Records you made by hand stay.'], check: { label: "Keep ServerDock's DNS records at Cloudflare", hint: 'They stay as they are and are no longer ServerDock’s.' } }
				: d.zone
					? { warnings: ['ServerDock has no DNS record of this name. A record you made by hand stays: delete it in Cloudflare.'] }
					: {})
		});
		if (!ok) return;
		const keep = !!confirm?.checked();
		busy = true;
		await say(`Removing ${name}…`);
		try {
			const out = await runAction<DomainChange>('domains.remove', { name, ...(keep ? { keep_dns: true } : {}) });
			const rr = out.record_result;
			if (rr && (!rr.done || rr.left?.length || rr.kept?.length)) domainNotice.records = rr;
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
	// A poll reads the domain again every few seconds: what is being chosen stays unless the saved value changed.
	const savedTo = $derived(d?.redirect_to ?? '');
	const savedPermanent = $derived(d?.redirect_permanent ?? false);
	$effect(() => {
		target = savedTo;
		permanent = savedPermanent;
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
				...(d.site_certificate?.installed ? [`The certificate of ${d.site_certificate.internal_ca ? 'the internal CA' : 'your own authority'} and its key stay on the server of the app.`] : []),
				...(stored ? [`The stored certificate ${stored} is kept in Settings › Certificates, for other domains to use.`] : []),
			],
			confirm: `Switch ${name} to automatic`
		});
		if (!ok) return;
		busy = true;
		await say(`Switching ${name} to automatic HTTPS…`);
		try {
			const out = await runAction<DomainChange>('domains.use_automatic', { name });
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
					['Source', d.source === 'upload' ? (d.certificate_name ? `Stored certificate ${d.certificate_name}` : d.site_certificate?.installed ? `Signed by ${d.site_certificate.internal_ca ? 'the internal CA' : 'your own authority'}; the key is on the server of the app` : priv ? 'The internal CA (no certificate is installed)' : d.site_certificate ? 'Your own authority (no certificate is installed)' : 'A stored certificate (none chosen yet)') : d.state === 'test' ? "Automatic (Let's Encrypt staging, test)" : "Automatic (Let's Encrypt)"],
					['Certificate check', d.challenge === 'dns' ? 'By a DNS check at Cloudflare' : d.challenge === 'http' ? 'Over HTTP' : ''],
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

{#if notFound}
	<Empty>
		<PageHeading>Domain not found</PageHeading>
		<p>There is no domain <code>{domainName}</code> on <code>{ref}</code>. It may have been removed.</p>
		<p><a class="button" href={domainsPath(ref)}>Back to Domains</a></p>
	</Empty>
{:else}
	<nav aria-label="Breadcrumb">
		<ol class="crumbs onbar" role="list">
			<li><a href="/projects">Projects</a></li>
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
	{#if result}<RecordResult {result} />{/if}
	{#if warnings.length}<ul class="warnings" data-testid="dns-warnings">{#each warnings as w (w)}<li>{w}</li>{/each}</ul>{/if}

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
			<div class="toolbar"><RefreshButton onclick={() => watch.refresh(true)} /></div>
		{/if}

		<div class="row">
			<Card id="https" title="HTTPS" subpage>
				{#if d.message}<DomainMessage message={d.message} />{/if}
				{#if wildcardBase(d.name)}<p class="hint">Serves every name one level below {wildcardBase(d.name)} that has no domain of its own here.</p>{/if}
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
				{#if d.records?.length}<RecordList records={d.records} />{/if}
				{#if may && fixable && noAddress}
					{const at = $derived(addressPlace(enrolled(svc?.server)))}
					<p class="banner" data-testid="no-address"><StatusIcon name="warn" /> ServerDock cannot {d.records?.length ? 'fix' : 'make'} this record yet: no public address is entered for {enrolled(svc?.server) || 'this server'}. Enter it first at <a href={at.href}>{at.text}</a>.</p>
				{:else if may && fixable}
					<div class="actions"><button type="button" onclick={fixRecords} aria-disabled={busy ? 'true' : undefined}>{d.records?.length ? 'Fix it' : 'Create record'}<span class="sr"> for {d.name}</span></button></div>
				{/if}
			</Card>
		</div>

		{#if may && svc && !priv}
			<div class="stack">
				<Card id="route" title="How visitors reach it" landmark={false}>
					<RouteCard
						domain={d}
						server={enrolled(svc.server)}
						problem={checked?.move_problem}
						ask={async (spec) => !!(await confirm?.ask(spec))}
						onsay={done}
						onnote={say}
						onfail={(e) => fail(e)}
						onchanged={() => watch.changed()}
						onwarnings={(w) => {
							result = undefined;
							warnings = w;
						}}
					/>
				</Card>
			</div>
		{/if}

		{#if may && !priv && !d.name.startsWith('*.') && !d.via}
			<div class="stack">
				<Card id="proxy" title="Cloudflare proxy" landmark={false}>
					<div class="cardtext">
						<p>{d.proxied ? `${d.name} is marked as behind Cloudflare's proxy.` : `${d.name} is not marked as behind Cloudflare's proxy.`}</p>
						{#if !d.proxied && !d.zone && dnsCode !== 'dns_cloudflare'}<p class="hint">It can be marked once DNS answers with Cloudflare's addresses: press Check again.</p>{/if}
					</div>
					{#if d.proxied}
						<div class="actions"><button type="button" onclick={() => setProxied(false)} aria-disabled={busy ? 'true' : undefined}>{d.zone ? "Turn off Cloudflare's proxy" : 'Remove the proxied mark'}</button></div>
					{:else if d.zone || dnsCode === 'dns_cloudflare'}
						<div class="actions"><button type="button" onclick={() => setProxied(true)} aria-disabled={busy ? 'true' : undefined}>{d.zone ? "Turn on Cloudflare's proxy" : 'Mark as proxied'}</button></div>
					{/if}
				</Card>
			</div>
		{/if}

		<div class="stack">
			<Card id="serves" title="What this server serves" landmark={false}>
				<div class="cardtext"><p>{d.redirect_to ? `Nothing itself: it sends every visitor to ${d.redirect_to}, with the same path.` : servesText(d, svc?.active_deploy, svcName)}</p></div>
				{#if may && (d.redirect_to || others.length)}
					<form novalidate onsubmit={redirect} data-hold={busy}>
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
						{#if !priv}<button type="button" onclick={useAutomatic} aria-disabled={busy ? 'true' : undefined}>Switch {d.name} to automatic HTTPS</button>{/if}
					</div>
				{:else}
					<ActionRow name="Your own certificate">
						Uses a stored certificate, for example a Cloudflare Origin certificate, or one your own authority signs, instead of Let’s Encrypt.
						{#snippet action()}<a class="button" href="{domainPath(ref, d.name)}/certificate">Use my own certificate<span class="sr"> for {d.name}</span></a>{/snippet}
					</ActionRow>
				{/if}
			</Card>
		</div>

		<div class="stack">
			<Card id="remove" title="Remove domain" landmark={false}>
				<ActionRow name="Remove this domain">
					Visitors can no longer reach <strong>{svcName}</strong> at {d.name}. {upload ? (d.certificate_name ? `The stored certificate ${d.certificate_name} is kept.` : '') : 'ServerDock keeps the stored certificate, so adding the domain again reuses it.'}
					{#snippet action()}<button type="button" class="danger-confirm" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Remove {d.name}</button>{/snippet}
				</ActionRow>
			</Card>
		</div>
		{:else}
			<p class="note">Changing or removing this domain needs an administrator.</p>
		{/if}
	{/if}
{/if}

<style>
	/* A long name, such as a wildcard's, has to break in the heading at twice the text size on a phone. */
	.head > div {
		min-width: 0;
	}
	.head :global(h1),
	.stack button {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	/* A domain name has no space to break at: in a card's sentence it breaks anywhere rather than widen the page. */
	.stack,
	.row {
		overflow-wrap: anywhere;
	}
	.sw {
		margin-top: 0.5rem;
	}
	.warnings {
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
	.hash {
		overflow-wrap: anywhere;
	}
</style>
