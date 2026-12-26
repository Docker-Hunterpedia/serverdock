<script lang="ts">
	// The domain's Certificate choice (plan 0027 D11, mockup 06 §4): Let's Encrypt (automatic), or a stored certificate whose
	// names cover this domain; or one signed by your own authority (plan 0046 D, SiteCert). "Upload new…" opens the same Add dialog as Settings > Certificates; the new certificate is
	// chosen when it covers this domain, and kept for later when it does not. The private key is only in that dialog.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../../../lib/Alerts.svelte';
	import CertDialog from '../../../../../../../../lib/CertDialog.svelte';
	import Card from '../../../../../../../../lib/Card.svelte';
	import PageHeading from '../../../../../../../../lib/PageHeading.svelte';
	import InternalCert from '../../../../../../../../lib/InternalCert.svelte';
	import SiteCert from '../../../../../../../../lib/SiteCert.svelte';
	import StepUpDialog from '../../../../../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../../../../../lib/api';
	import { dateOnly, stepCtx, type Cert, type CertSaved } from '../../../../../../../../lib/certs';
	import { domainPath, domainsPath, listDomains, type Domain, type DomainChange } from '../../../../../../../../lib/domains';
	import { privateName, zoneHolds, type CA, type CAs } from '../../../../../../../../lib/internalca';
	import { notDone, servicePath } from '../../../../../../../../lib/services';

	const project = $derived(page.params.project ?? '');
	const svcName = $derived(page.params.name ?? '');
	const name = $derived((page.params.domain ?? '').toLowerCase());
	const ref = $derived(`${project}/${svcName}`);

	let existing: Domain | undefined = $state();
	let certs: Cert[] = $state([]);
	let loaded = $state(false);
	let choice = $state<'acme' | 'stored' | 'own' | 'internal'>('acme');
	let cas: CA[] = $state([]);
	// A private name (plan 0046 G): no public certificate.
	const priv = $derived(privateName(name));
	const internal = $derived(priv || !!existing?.site_certificate?.internal_ca || cas.some((c) => c.state === 'active' && zoneHolds(c.zones, name)));
	// The enrolled server the app is on; empty for this one.
	let server = $state('');
	let picked = $state(0);
	let error: string | null = $state(null);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let add: CertDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	/** The stored certificates whose names cover this domain: what the server lists as "covers". */
	const covering = $derived(certs.filter((c) => c.covers.includes(name)));
	const chosen = $derived(covering.find((c) => c.id === picked));
	const current = $derived(existing?.source === 'upload' ? existing.certificate_id : undefined);

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const [l, cs, svc, ca] = await Promise.all([listDomains(ref, c.signal), runAction<{ certificates: Cert[] }>('certificates.list', {}, c.signal), runAction<{ server?: string }>('services.get', { service: ref }, c.signal), runAction<CAs>('internal_ca.get', {}, c.signal).catch(() => ({ cas: [] as CA[] }))]);
			if (c !== ctrl) return;
			existing = l.domains.find((d) => d.name === name);
			certs = cs.certificates;
			cas = ca.cas;
			server = svc.server && svc.server !== 'local' ? svc.server : '';
			loaded = true;
			if (existing?.site_certificate?.internal_ca && existing.source === 'upload' && !existing.certificate_id) {
				choice = 'internal';
				picked = covering[0]?.id ?? 0;
			} else if (privateName(name) && !existing?.certificate_id && !existing?.site_certificate) {
				choice = 'internal';
				picked = covering[0]?.id ?? 0;
			} else if (existing?.site_certificate && (existing.source !== 'upload' ? existing.site_certificate.state !== 'installed' : !existing.certificate_id)) {
				choice = 'own';
				picked = covering[0]?.id ?? 0;
			} else if (existing?.source === 'upload') {
				choice = 'stored';
				picked = existing.certificate_id ?? covering[0]?.id ?? 0;
			} else if (!picked) picked = covering[0]?.id ?? 0;
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			error = 'Could not load the certificates. Try again in a moment.';
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepCtx.why, stepCtx.verb));
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
	});

	async function stop(msg: string) {
		status = '';
		error = msg;
		await tick();
		alerts?.focus();
	}
	const signedOut = (e: ApiError) => void goto(`/signed-out?reason=${signedOutReason(e.code)}`);

	// After the own-authority card changed something: read the domain again, and keep the choice.
	async function reread() {
		try {
			existing = (await listDomains(ref)).domains.find((d) => d.name === name) ?? existing;
			if (internal) cas = (await runAction<CAs>('internal_ca.get')).cas;
		} catch {
			/* what is shown stays; the status says what was done */
		}
	}
	function say(text: string) {
		error = null;
		status = text;
	}
	async function caught(err: unknown, prefix: string) {
		if (err instanceof Cancelled) return say('Cancelled. Nothing was changed.');
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) return signedOut(err);
		await stop(notDone(prefix, err));
	}

	async function uploaded(out: CertSaved) {
		await load();
		if (out.certificate.covers.includes(name)) {
			choice = 'stored';
			picked = out.certificate.id;
			error = null;
			status = `Saved as ${out.certificate.name}. It covers ${name}: choose Use this certificate to switch.`;
		} else {
			status = `Saved as ${out.certificate.name}. It doesn't cover ${name}, so it is not chosen. It stays in Settings › Certificates for other domains.`;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || choice === 'own' || choice === 'internal') return;
		error = null;
		busy = true;
		try {
			if (choice === 'acme') {
				stepCtx.why = `to switch ${name} to automatic HTTPS`;
				stepCtx.verb = `Switch ${name} to automatic`;
				status = `Switching ${name} to automatic HTTPS…`;
				await withStepUp(() => runAction<DomainChange>('domains.use_automatic', { name }));
				await goto(domainPath(ref, name));
			} else {
				if (!chosen) return void (await stop('Choose a stored certificate, or upload a new one.'));
				stepCtx.why = `to use the certificate ${chosen.name} for ${name}`;
				stepCtx.verb = 'Use this certificate';
				status = `Switching ${name} to ${chosen.name}…`;
				await withStepUp(() => runAction<DomainChange>('domains.use_certificate', { name, certificate_id: chosen.id }));
				await goto(domainPath(ref, name));
			}
		} catch (err) {
			if (err instanceof Cancelled) return void (status = 'Cancelled. Nothing was changed.');
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return signedOut(err);
			await stop(notDone('Not changed: ', err));
		} finally {
			busy = false;
		}
	}
	const unchanged = $derived(choice === 'acme' ? existing?.source !== 'upload' : !!current && current === picked);
</script>

<svelte:head>
	<title>Certificate · {name} · {svcName} · {project} · ServerDock</title>
</svelte:head>

<StepUpDialog bind:this={stepUp} />
<CertDialog bind:this={add} onsaved={uploaded} onsignedout={signedOut} />

<nav aria-label="Breadcrumb">
	<ol class="crumbs" role="list">
		<li><a href="/services">Services</a></li>
		<li>{project}</li>
		<li><a href={servicePath({ project, name: svcName })}>{svcName}</a></li>
		<li><a href={domainsPath(ref)}>Domains</a></li>
		<li><a href={domainPath(ref, name)}>{name}</a></li>
		<li><span aria-current="page">Certificate</span></li>
	</ol>
</nav>
<div class="head"><div><PageHeading>Certificate for {name}</PageHeading></div></div>

<Alerts {error} {status} bind:this={alerts} />

{#if !loaded && !error}
	<p class="note">Loading…</p>
{:else if loaded}
	<form novalidate onsubmit={save} class="narrow" aria-busy={busy} data-hold={busy}>
		<Card id="choice" title="Certificate" landmark={false}>
			<fieldset>
				<legend class="sr">Where the certificate for {name} comes from</legend>
				{#if !priv}
				<label class="radio"><input type="radio" name="source" value="acme" bind:group={choice} aria-describedby="src-acme-h" /> Let's Encrypt (automatic)</label>
				<p id="src-acme-h" class="hint">Free. ServerDock gets it and renews it. The domain must point at this server.</p>
				{/if}
				{#if internal}
				<label class="radio"><input type="radio" name="source" value="internal" bind:group={choice} aria-describedby="src-ica-h" /> A certificate of the internal CA</label>
				<p id="src-ica-h" class="hint">This panel signs it. Only devices with its root accept it.</p>
				{/if}
				{#if !server}
				<label class="radio"><input type="radio" name="source" value="stored" bind:group={choice} aria-describedby="src-stored-h" /> A stored certificate</label>
				<div id="src-stored-h" class="stored">
					{#if covering.length === 0}
						<p class="hint" data-testid="none-cover">None of your {certs.length} stored {certs.length === 1 ? 'certificate covers' : 'certificates covers'} {name}.</p>
					{:else}
						<div class="field">
							<label for="cert-pick">Certificate</label>
							<select id="cert-pick" bind:value={picked} disabled={choice !== 'stored'} aria-describedby="cert-pick-h">
								{#each covering as c (c.id)}<option value={c.id}>{c.name} ({c.sans.slice(0, 2).join(', ')}, {c.not_after ? `until ${dateOnly(c.not_after).slice(0, 4)}` : 'expiry date unknown'})</option>{/each}
							</select>
						</div>
						<p id="cert-pick-h" class="hint">Only certificates that cover {name} are listed: {covering.length} of {certs.length}.</p>
					{/if}
					{#if chosen?.cloudflare_origin}
						<p data-testid="cf-note"><span aria-hidden="true">◇</span> {chosen.name} is a Cloudflare Origin certificate. Keep the orange cloud on for {name}, with SSL/TLS set to <strong>Full (strict)</strong>.</p>
					{/if}
					<p><button type="button" onclick={() => add?.open('add')}>Upload new…</button></p>
				</div>
				{/if}
				<label class="radio"><input type="radio" name="source" value="own" bind:group={choice} aria-describedby="src-own-h" /> A certificate signed by your own authority</label>
				<p id="src-own-h" class="hint">The key is made on {server || 'this server'}; you have the request signed.{#if server}{' '}A stored certificate cannot be used on {server}: its key would have to be sent there.{/if}</p>
			</fieldset>
			<div class="actions">
				{#if choice !== 'own' && choice !== 'internal'}
					<button type="submit" class="primary" aria-disabled={busy || unchanged ? 'true' : undefined}>{choice === 'acme' ? 'Use Let\'s Encrypt…' : 'Use this certificate…'}</button>
				{/if}
				{#if !server}<a class="button" href="/settings/certificates">Manage certificates</a>{/if}
				<a class="button" href={domainPath(ref, name)}>Cancel</a>
			</div>
			{#if unchanged && choice !== 'own' && choice !== 'internal'}<p class="hint">This is already what {name} uses.</p>{/if}
		</Card>
	</form>
	{#if choice === 'internal' && existing}
		<div class="narrow">
			<InternalCert domain={existing} {server} {cas} {say} fail={stop} {caught} changed={reread} />
		</div>
	{/if}
	{#if choice === 'own' && existing}
		<div class="narrow">
			<SiteCert domain={existing} {server} {say} fail={stop} {caught} changed={reread} />
		</div>
	{/if}
{/if}

<style>
	fieldset {
		margin: 0;
		padding: 0;
		border: 0;
	}
	.radio {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.radio input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.radio + .hint {
		margin-top: 0;
	}
	.stored {
		margin-left: 1.75rem;
	}
	select {
		display: block;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
		max-width: 100%;
	}
</style>
