<script lang="ts">
	// Add domain (plan 0006 step 12, UI item 1): the name, how its certificate comes, an optional
	// Check DNS, then a confirmation that names the domain, the service and what happens next.
	// One status region: the Check DNS result is said there once, and focus stays on the button.
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../../../../lib/DnsResult.svelte';
	import Field from '../../../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, signedOutReason } from '../../../../../../../lib/api';
	import { checkDomain, checkFailure, dnsAnnouncement, domainPath, DNS_NOT_READY, domainsPath, listDomains, recordsHint, rememberAddrs, splitHeading, type DnsCheck, type Domain, type DomainChange } from '../../../../../../../lib/domains';
	import { acceptingNames, addressEntered, addressPlace, DEEP_NAME, deepName, listZones, namesQuestion, proxyWarnings, enrolled, wildcardBase, zoneFor, type Schemas, type Zones } from '../../../../../../../lib/dns';
	import { domainNotice } from '../../../../../../../lib/domainflow.svelte';
	import { DEVICES_ONLY, privateName } from '../../../../../../../lib/internalca';
	import { getService, notDone, servicePath } from '../../../../../../../lib/services';
	import { absolute } from '../../../../../../../lib/time';

	const project = $derived(page.params.project ?? '');
	const svcName = $derived(page.params.name ?? '');
	const ref = $derived(`${project}/${svcName}`);

	let name = $state('');
	let source: 'automatic' | 'upload' = $state('automatic');
	let test = $state(false);
	let nameError = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let result: DnsCheck | undefined = $state();
	let checking = $state(false);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let others: Domain[] = [];
	let ctrl: AbortController | undefined;
	let dnsInfo: Zones | undefined = $state();
	const zones = $derived(dnsInfo?.zones ?? []);
	/** The service's enrolled server; empty: this one. */
	let server = $state('');
	/** Which server the service is on has been read. */
	let serverKnown = $state(false);
	let createRecord = $state(false);
	let proxied = $state(false);
	let acceptDeep = $state(false);
	let via = $state<'direct' | 'tunnel'>('direct');
	/** The service's server has a Cloudflare tunnel that is wanted running. */
	let hasTunnel = $state(false);

	onMount(() => {
		ctrl = new AbortController();
		// Only for the confirmation's note about another failing domain; the page works without it.
		listDomains(undefined, ctrl.signal).then(
			(l) => (others = l.domains),
			() => {}
		);
		// Without these the page offers no DNS record; the domain can be added all the same.
		listZones(ctrl.signal).then(
			(z) => (dnsInfo = z),
			() => {}
		);
		getService(ref, ctrl.signal).then(
			(s) => {
				server = enrolled(s.server);
				serverKnown = true;
				// Only an administrator is told; anyone else gets no tunnel choice.
				runAction<Schemas['TunnelStatusOutput']>('tunnel.status', server ? { server } : {}, ctrl?.signal).then(
					(t) => (hasTunnel = t.exists && t.state === 'on'),
					() => {}
				);
			},
			() => {}
		);
	});
	onDestroy(() => {
		ctrl?.abort();
	});
	beforeNavigate(() => confirm?.close());

	const typed = $derived(name.trim().toLowerCase());
	const base = $derived(wildcardBase(typed));
	const wildcard = $derived(!!base);
	/** A private name (plan 0046 G): no public authority is asked and nothing goes into public DNS. */
	const priv = $derived(privateName(typed));
	const zone = $derived(zoneFor(base || typed, zones));
	const behindCloudflare = $derived(result?.name === typed && result.code === 'dns_cloudflare');
	// A wildcard gets no proxy choice here, as its page has none.
	const canProxy = $derived(!wildcard && (!!zone || behindCloudflare));
	const tunnelChoice = $derived(hasTunnel && !!zone);
	const tunnel = $derived(tunnelChoice && via === 'tunnel');
	/** No record can be made: the app's server has no public address entered. */
	const noAddress = $derived(serverKnown && !!dnsInfo && !addressEntered(dnsInfo, server));
	// A tunnel name gets its own record, and is behind Cloudflare by itself.
	const create = $derived(!tunnel && createRecord && !!zone && !noAddress);
	const mark = $derived(!tunnel && proxied && canProxy);
	const deep = $derived((mark || tunnel) && !!zone && deepName(typed, zone.zone));
	const byDns = $derived(!!zone && !server && source === 'automatic' && !priv);

	const hint = $derived(`For example shop.example.com. At your DNS provider, point it at this server: ${recordsHint()}.`);

	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		summary = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	async function checkDns() {
		if (checking) return;
		if (!typed) {
			nameError = 'Enter a domain name such as shop.example.com.';
			await fail('Enter a domain name first, then check its DNS.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			return;
		}
		nameError = '';
		summary = null;
		links = [];
		checking = true;
		result = undefined;
		status = `Checking DNS for ${typed}…`;
		try {
			const r = await checkDomain(typed);
			rememberAddrs(r);
			result = r;
			status = '';
			await tick();
			status = dnsAnnouncement(r);
		} catch (e) {
			status = '';
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			await fail(checkFailure(e));
		} finally {
			checking = false;
		}
	}

	/** The notes the confirmation adds when they apply: DNS not ready, and another name still failing. */
	function notes(): string[] {
		const out: string[] = [];
		if (!priv && source === 'automatic' && !create && result && result.name === typed && DNS_NOT_READY.includes(result.code)) {
			out.push(`DNS isn't ready: ${splitHeading(result.message.heading).word}. ${result.message.happened.trim()} The certificate request will fail until it does; ServerDock keeps retrying automatically.`);
		}
		const failing = others.find((d) => d.source === 'automatic' && (d.state === 'needs_action' || d.state === 'paused') && d.code !== 'proxy_config_failed');
		if (failing) {
			out.push(`${failing.name} is still failing to get a certificate. Adding a domain reloads the proxy, and a reload retries every name that has no certificate yet. Let's Encrypt limits failed attempts, so ServerDock pauses a name that keeps failing.`);
		}
		return out;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		status = '';
		if (!typed) {
			nameError = 'Enter a domain name such as shop.example.com.';
			await fail('The domain was not added. Fix the problem and add it again.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			return;
		}
		nameError = '';
		summary = null;
		links = [];
		const upload = priv || source === 'upload';
		if (deep && !acceptDeep) {
			await fail('The domain was not added. Accept the certificate warning, or leave the proxy off.', [{ id: 'f-deep', text: 'Accept the certificate warning' }]);
			return;
		}
		// What was ticked for Cloudflare is named in the confirmation as well.
		const dnsLines = [
			...(create ? [`ServerDock also makes ${mark ? 'a proxied' : 'a'} DNS record of ${typed} in the Cloudflare zone ${zone?.zone}, with the address entered for ${server || 'this server'}${mark ? ", so visitors go through Cloudflare's proxy" : ''}.`] : []),
			...(mark && !create ? [`ServerDock marks ${typed} as behind Cloudflare's proxy. It changes no DNS record.`] : [])
		];
		const ok = await confirm?.ask({
			title: `Add ${typed} to ${svcName}?`,
			lines: tunnel
				? [`ServerDock will add ${typed} to the service ${svcName}, reached through the Cloudflare tunnel of ${server || 'this server'}, and make its DNS record in the zone ${zone?.zone}.`]
				: priv
				? [`ServerDock will add ${typed} to the service ${svcName}. No public authority certifies a private name.`, 'On the next screen the internal CA signs its certificate. Until then visitors see a certificate warning.']
				: upload
				? [
						`ServerDock will add ${typed} to the service ${svcName} and wait for a certificate you upload. Until you upload one, visitors see a certificate warning, or Cloudflare error 526.`,
						'You upload the certificate and key on the next screen.',
						...dnsLines
					]
				: [
						`ServerDock will add ${typed} to the service ${svcName} and start getting a free certificate from Let's Encrypt for it.${test ? ' It uses the test service, so browsers will warn.' : ` Visitors who open ${typed} will reach ${svcName}.`}`,
						'This takes a few minutes. The proxy loads the new configuration once; your other apps keep serving.',
						...dnsLines
					],
			warnings: [...notes(), ...(deep ? [DEEP_NAME] : [])],
			confirm: `Add ${typed}`
		});
		if (!ok) return;
		const dns = create || mark || deep ? { dns: { ...(create ? { create: true } : {}), ...(mark ? { proxied: true } : {}), ...(deep ? { accept_deep_name: true } : {}) } } : {};
		busy = true;
		status = `Adding ${typed}…`;
		try {
			const input = { service: ref, name: typed, source: upload ? 'upload' : source, ...(!upload && test ? { test_certs: true } : {}), ...(tunnel ? { via: 'tunnel' } : {}), ...dns };
			const slow = tunnel || 'dns' in dns;
			const out = await acceptingNames(
				(accept) => runAction<DomainChange>('domains.add', { ...input, ...accept }, slow ? giveUpAfter(90_000) : undefined),
				async (names) => !!(await confirm?.ask(namesQuestion(names, `Accept and add ${typed}`)))
			);
			const added = out.domain.name;
			status = '';
			// What happened to the record and what Cloudflare's side still needs is said on the next page, and the records stay in view there.
			const extra = [out.record_result?.message, ...(out.warnings ?? [])].filter(Boolean).join(' ');
			const rr = out.record_result;
			if (rr && (!rr.done || rr.left?.length || rr.kept?.length)) domainNotice.records = rr;
			if (upload) {
				const next = priv ? 'Choose the internal CA for its certificate now.' : 'Upload its certificate and key now.';
				domainNotice.message = out.applied ? `${added} was added. ${next}` : `${added} was added. ${out.notice ?? ''} ${next}`.replace(/\s+/g, ' ');
				if (extra) domainNotice.message += ` ${extra}`;
				await goto(`${domainPath(ref, added)}/certificate`);
			} else {
				domainNotice.message = out.applied ? `${added} was added. ServerDock is getting a certificate; it shows Setting up HTTPS until Let's Encrypt answers.` : `${added} was added. ${out.notice ?? ''}`.trim();
				if (extra) domainNotice.message += ` ${extra}`;
				// With a record or a proxy mark, the domain's own page shows what Cloudflare has.
				await goto(slow ? domainPath(ref, added) : domainsPath(ref));
			}
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. The domain was not added.';
				return;
			}
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(err.code)}`));
			// A wildcard's refusals are about what it needs; with DNS choices a refusal is mostly about the zone, the address or the proxy, not about the name.
			if ((err.status === 400 || err.status === 409) && !('dns' in dns) && !tunnel && !wildcard) {
				// The server's words go to the field once; the summary says where to look.
				nameError = err.message.replace(/^[a-z_.]+:\s*/i, '');
				await fail('The domain was not added.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			} else await fail(notDone('The domain was not added: ', err));
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Add domain · {svcName} · {project} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirm} />

<nav aria-label="Breadcrumb">
	<ol class="crumbs onbar" role="list">
		<li><a href="/projects">Projects</a></li>
		<li>{project}</li>
		<li><a href={servicePath({ project, name: svcName })}>{svcName}</a></li>
		<li><a href={domainsPath(ref)}>Domains</a></li>
		<li><span aria-current="page">Add domain</span></li>
	</ol>
</nav>
<div class="head"><div><PageHeading>Add domain</PageHeading></div></div>

<Alerts error={summary} {links} {status} bind:this={alerts} />

<form novalidate onsubmit={submit} class="narrow" aria-busy={busy}>
	<Card id="add" title="Add domain to {svcName}" landmark={false}>
	<Field id="f-name" label="Domain name" bind:value={name} autocomplete="off" error={nameError} {hint} />

	{#if wildcard}
		<div class="wild" data-testid="wildcard-note">
			<p>{typed} serves every name one level below {base}, such as a.{base}. It does not serve a.b.{base} or {base} itself, nor a name that has its own domain here or its own DNS record at Cloudflare.</p>
			{#if source === 'upload'}
				<p>The certificate you upload must be for exactly {typed}.</p>
			{:else if zone}
				<p>Its certificate comes by a DNS check in the Cloudflare zone {zone.zone}.</p>
			{:else}
				<p>An automatic certificate needs a stored Cloudflare zone for {base} (<a href="/settings/dns">Settings › DNS</a>). Without one, upload your own certificate.</p>
			{/if}
			{#if server && source === 'automatic'}
				<p>With that check {server} can get certificates for {base} and every name below it. It keeps them when the domain is removed or the server is revoked, and for up to 30 days it can get new ones. A level of its own, such as *.apps.{base}, keeps this smaller. The certificate renews only while this panel can be reached.</p>
			{/if}
		</div>
	{/if}

	{#if priv}
		<div class="wild" data-testid="private-note">
			<p>{typed} is a private name: it gets a certificate of the internal CA, which you choose on the next screen.</p>
			<p>{DEVICES_ONLY}</p>
			<p>ServerDock makes no DNS record for it: your own network must resolve it to {server || 'this server'}.</p>
		</div>
	{:else}
	<fieldset aria-describedby="cert-hint">
		<legend>Certificate</legend>
		<p class="hint" id="cert-hint">How this domain gets its HTTPS certificate. You can change it later.</p>
		<div class="choices">
			<div class="choice">
				<input type="radio" name="source" id="src-auto" value="automatic" bind:group={source} aria-describedby="src-auto-h" />
				<label for="src-auto">Automatic (Let's Encrypt), recommended</label>
				<p class="hint" id="src-auto-h">Free. ServerDock gets the certificate and renews it. Needs ports 80 and 443 open to the internet.</p>
			</div>
			<div class="choice">
				<input type="radio" name="source" id="src-up" value="upload" bind:group={source} aria-describedby="src-up-h" />
				<label for="src-up">I'll upload my own (for example a Cloudflare Origin certificate)</label>
				<p class="hint" id="src-up-h">You add the domain now and upload the certificate and key on the next screen. Until then visitors see a certificate warning.</p>
			</div>
		</div>
	</fieldset>
	{/if}

	{#if tunnelChoice}
		<fieldset>
			<legend>How visitors reach it</legend>
			<div class="choices">
				<div class="choice">
					<input type="radio" name="via" id="via-direct" value="direct" bind:group={via} aria-describedby="via-direct-h" />
					<label for="via-direct">Directly</label>
					<p class="hint" id="via-direct-h">{proxied && canProxy ? "The record holds the server's address, and Cloudflare's proxy passes visitors on to it." : "DNS names the server's address."} Ports 80 and 443 are open to the internet.</p>
				</div>
				<div class="choice">
					<input type="radio" name="via" id="via-tunnel" value="tunnel" bind:group={via} aria-describedby="via-tunnel-h" />
					<label for="via-tunnel">Through the Cloudflare tunnel</label>
					<p class="hint" id="via-tunnel-h">ServerDock makes the record itself. No port has to be open.</p>
				</div>
			</div>
		</fieldset>
	{/if}
	{#if tunnel && deep}
		<label class="chk"><input type="checkbox" id="f-deep" bind:checked={acceptDeep} /><span>I accept: {DEEP_NAME}</span></label>
	{/if}
	{#if zone && !tunnel && noAddress}
		{const at = $derived(addressPlace(server))}
		<p class="banner" data-testid="no-address"><StatusIcon name="warn" /> ServerDock cannot make the DNS record yet: no public address is entered for {server || 'this server'}. Enter it first at <a href={at.href}>{at.text}</a>, or add the domain and make the record yourself.</p>
	{:else if zone && !tunnel}
		<div class="field">
			<label class="chk"><input type="checkbox" id="f-create" bind:checked={createRecord} aria-describedby="create-h" /><span>Create the DNS record for me</span></label>
			<p class="hint indent" id="create-h">ServerDock makes the record in the Cloudflare zone {zone.zone}, with the address entered for {server || 'this server'} (<a href="/settings/dns">Settings › DNS</a>).</p>
		</div>
	{/if}
	{#if canProxy && !tunnel}
		<div class="field">
			<label class="chk"><input type="checkbox" id="f-proxied" bind:checked={proxied} aria-describedby="proxied-h" /><span>Behind Cloudflare's proxy</span></label>
			<p class="hint indent" id="proxied-h">{zone && !noAddress ? 'With the record, ServerDock turns the proxy on for it.' : 'Only marks the name as proxied: ServerDock changes no record.'}</p>
			{#if proxied}
				<ul class="indent hint" data-testid="proxy-warnings">{#each proxyWarnings(zone, byDns, absolute) as w (w)}<li>{w}</li>{/each}</ul>
				{#if deep}
					<label class="chk"><input type="checkbox" id="f-deep" bind:checked={acceptDeep} /><span>I accept: {DEEP_NAME}</span></label>
				{/if}
			{/if}
		</div>
	{/if}

	{#if source === 'automatic' && !priv}
		<div class="field">
			<label class="chk"><input type="checkbox" id="f-test" bind:checked={test} aria-describedby="test-h" /><span>Use test certificates while I set this up (browsers will warn)</span></label>
			<p class="hint indent" id="test-h">Let's Encrypt's staging service has much higher limits, so you can try things safely. Switch to real certificates when you are done.</p>
		</div>
	{/if}

	<div class="actions dns-actions">
		<button type="button" id="check-dns" onclick={checkDns} aria-disabled={checking ? 'true' : undefined} aria-describedby="check-dns-h dns-result">Check DNS</button>
		<span class="hint nomargin" id="check-dns-h">Optional. Looks up the name and tests whether it reaches this server.</span>
	</div>
	<div id="dns-result" class="result">{#if result}<DnsResult {result} />{/if}</div>

	<div class="actions">
		<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Adding the domain…' : 'Add domain'}</button>
		<a class="button" href={domainsPath(ref)}>Cancel</a>
	</div>
	</Card>
</form>

<style>
	/* A fieldset is otherwise as wide as its longest line: at twice the text size on a phone that is wider than the page. */
	fieldset {
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	.wild {
		overflow-wrap: anywhere;
	}
	.indent {
		margin: 0 0 0 1.75rem;
		/* The challenge path has no break point of its own. */
		overflow-wrap: anywhere;
	}
	.dns-actions {
		margin-top: 0;
		align-items: center;
	}
	.nomargin {
		margin: 0;
	}
	.result {
		margin-top: 0.75rem;
	}
</style>
