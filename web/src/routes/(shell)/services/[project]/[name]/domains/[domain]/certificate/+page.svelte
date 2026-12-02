<script lang="ts">
	// Upload certificate (plan 0006 step 12, UI item 3). The private key text lives only in this
	// page's memory: never in a store, an address, history state or browser storage. It is emptied
	// on success, on every failed submit and when the page goes away; a step-up (a fresh
	// authenticator code) is needed for every upload.
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../../../lib/Alerts.svelte';
	import PageHeading from '../../../../../../../../lib/PageHeading.svelte';
	import PemField from '../../../../../../../../lib/PemField.svelte';
	import StepUpDialog from '../../../../../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../../../../../lib/api';
	import { absoluteUTC, domainPath, domainsPath, listDomains, type Domain, type DomainChange } from '../../../../../../../../lib/domains';
	import { mutationMessage, servicePath } from '../../../../../../../../lib/services';

	const project = $derived(page.params.project ?? '');
	const svcName = $derived(page.params.name ?? '');
	const name = $derived((page.params.domain ?? '').toLowerCase());
	const ref = $derived(`${project}/${svcName}`);

	const MAX_CHAIN = 32 * 1024;
	const MAX_KEY = 16 * 1024;

	let chain = $state('');
	let key = $state('');
	let chainEl: HTMLTextAreaElement | undefined = $state();
	let keyEl: HTMLTextAreaElement | undefined = $state();
	let chainField: PemField | undefined = $state();
	let keyField: PemField | undefined = $state();
	let chainError = $state('');
	let keyError = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let existing: Domain | undefined = $state();
	let done: DomainChange | undefined = $state();
	let doneHeading: HTMLElement | undefined = $state();
	const replacing = $derived(!!existing?.sha256);

	/** The key text goes: the state, the box and (through the component) the file name. */
	function wipeKey() {
		key = '';
		if (keyEl) keyEl.value = '';
		keyField?.clear();
	}

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(`to upload a certificate for ${name}`, 'Upload certificate'));
		addEventListener('pagehide', wipeKey);
		const ctrl = new AbortController();
		listDomains(ref, ctrl.signal).then(
			(l) => (existing = l.domains.find((d) => d.name === name)),
			() => {}
		);
		return () => {
			ctrl.abort();
			removeEventListener('pagehide', wipeKey);
		};
	});
	onDestroy(() => {
		setStepUpHandler(undefined);
		wipeKey();
		chain = '';
	});
	beforeNavigate(wipeKey);

	async function stop(msg: string, l: { id: string; text: string }[]) {
		status = '';
		summary = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	/** Which box a refusal is about, from its words (the server sends one message). */
	function aboutKey(msg: string): boolean {
		return /private key|key field|^RSA |^ECDSA |^Only RSA/i.test(msg);
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		status = '';
		chainError = '';
		keyError = '';
		const probs: { id: string; text: string }[] = [];
		if (!chain.trim()) {
			chainError = 'Paste the certificate chain, or choose its file.';
			probs.push({ id: 'f-chain', text: `Certificate chain: ${chainError}` });
		} else if (new TextEncoder().encode(chain).length > MAX_CHAIN) {
			chainError = 'The chain is larger than 32 KiB.';
			probs.push({ id: 'f-chain', text: `Certificate chain: ${chainError}` });
		}
		if (!key.trim()) {
			keyError = 'Paste the private key, or choose its file.';
			probs.push({ id: 'f-key', text: `Private key: ${keyError}` });
		} else if (new TextEncoder().encode(key).length > MAX_KEY) {
			keyError = 'The key is larger than 16 KiB.';
			probs.push({ id: 'f-key', text: `Private key: ${keyError}` });
			wipeKey();
		}
		if (probs.length) return stop(`${probs.length} ${probs.length === 1 ? 'problem' : 'problems'}. The certificate was not uploaded. Fix ${probs.length === 1 ? 'it' : 'them'} and upload again.`, probs);
		summary = null;
		links = [];
		busy = true;
		status = `Uploading the certificate for ${name}…`;
		try {
			const out = await withStepUp(() => runAction<DomainChange>('domains.set_certificate', { name, chain_pem: chain, key_pem: key }));
			// Success: the key and the chain are gone from memory and from the page before anything else is said.
			wipeKey();
			chain = '';
			done = out;
			status = out.applied ? `Certificate uploaded for ${name}. It is being served now.` : `Certificate uploaded for ${name}. ${out.notice ?? ''}`.trim();
			await tick();
			doneHeading?.focus();
		} catch (err) {
			// Whatever happened, the key text goes before anything else is said or thrown.
			wipeKey();
			if (err instanceof Cancelled) {
				keyError = 'Add the private key again.';
				status = 'Cancelled. Nothing was uploaded. The private key box was emptied for safety: add the key again.';
				return;
			}
			if (!(err instanceof ApiError)) throw err;
			// A failed submit: the key box is emptied whatever went wrong; the chain stays.
			if (err.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(err.code)}`));
			keyError = 'Add the private key again.';
			const again = { id: 'f-key', text: 'Private key: add the private key again. The box was emptied for safety.' };
			if (err.code === 'network') {
				await stop('Not uploaded: could not reach the server. Nothing was changed.', [again]);
			} else if (err.status === 400 || err.status === 409) {
				const l: { id: string; text: string }[] = [];
				if (aboutKey(err.message)) {
					l.push({ id: 'f-key', text: `Private key: add the private key again. The box was emptied for safety. ${err.message}` });
				} else {
					chainError = 'Fix the certificate chain, as described in the summary.';
					l.push({ id: 'f-chain', text: `Certificate chain: ${err.message}` }, again);
				}
				await stop(`${l.length} ${l.length === 1 ? 'problem' : 'problems'}. The certificate was not uploaded. Fix ${l.length === 1 ? 'it' : 'them'} and upload again.`, l);
			} else {
				await stop(`The certificate was not uploaded: ${mutationMessage(err)}`, [again]);
			}
		} finally {
			busy = false;
		}
	}

	/** A chosen file is said once in the page's status region (its name and size, never its content). */
	async function chosen(text: string) {
		summary = null;
		links = [];
		status = '';
		await tick();
		status = text;
	}

	function problem(msg: string) {
		status = '';
		summary = msg;
		links = [];
		void tick().then(() => alerts?.focus());
	}

	const cf = $derived(done?.domain.cloudflare_origin);
</script>

<svelte:head>
	<title>{replacing ? 'Replace' : 'Upload'} certificate · {name} · {svcName} · {project} · ServerDock</title>
</svelte:head>

<StepUpDialog bind:this={stepUp} />

<PageHeading>{done ? 'Certificate uploaded' : replacing ? 'Replace certificate' : 'Upload certificate'}</PageHeading>
<p class="note"><a href="/services">Services</a> / {project} / <a href={servicePath({ project, name: svcName })}>{svcName}</a> / <a href={domainsPath(ref)}>Domains</a> / <a href={domainPath(ref, name)}>{name}</a> / {replacing ? 'Replace certificate' : 'Upload certificate'}</p>

<Alerts error={summary} {links} {status} bind:this={alerts} />

{#if done}
	<section aria-labelledby="done-h" class="done" data-testid="upload-done">
		<h2 id="done-h" tabindex="-1" bind:this={doneHeading}>Uploaded certificate</h2>
		<dl class="kv">
			<dt>Domain</dt><dd>{done.domain.name}</dd>
			{#if done.domain.issuer}<dt>Issuer</dt><dd>{done.domain.issuer}</dd>{/if}
			{#if done.domain.not_before}<dt>Valid from</dt><dd>{absoluteUTC(done.domain.not_before)}</dd>{/if}
			{#if done.domain.not_after}<dt>Expires</dt><dd>{absoluteUTC(done.domain.not_after)}</dd>{/if}
			{#if done.domain.sha256}<dt>SHA-256</dt><dd><code>{done.domain.sha256}</code></dd>{/if}
			<dt>Private key</dt><dd>Stored encrypted. It is never shown again.</dd>
		</dl>
		{#if cf}<p><span aria-hidden="true">◇</span> This is a Cloudflare Origin certificate. Only Cloudflare trusts it, so keep the orange cloud on for {done.domain.name}.</p>{/if}
		{#each done.warnings ?? [] as w (w)}<p><span aria-hidden="true">◇</span> {w}</p>{/each}
		<p><a class="button" href={domainPath(ref, name)}>Back to {name}<span class="sr"> details</span></a></p>
	</section>
{:else}
	<form novalidate onsubmit={submit} class="form" aria-busy={busy}>
		<h2>{replacing ? `Replace the certificate for ${name}` : `Upload a certificate for ${name}`}</h2>
		<div class="banner">
			<p>
				<strong>About Cloudflare Origin certificates.</strong> A Cloudflare Origin certificate is a free certificate that only Cloudflare trusts. Use it when this domain stays proxied through Cloudflare (orange cloud) with SSL/TLS set to <strong>Full (strict)</strong>. If you turn the proxy off, visitors' browsers will reject it. It doesn't stop anyone from reaching this server directly; ServerDock can't yet limit this domain to Cloudflare. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.
			</p>
		</div>
		<PemField
			id="f-chain"
			label="Certificate chain (PEM)"
			hint="The certificate for {name} first, then any intermediate certificates. At most 32 KiB and 5 certificates."
			bind:value={chain}
			bind:el={chainEl}
			bind:this={chainField}
			error={chainError}
			rows={8}
			maxBytes={MAX_CHAIN}
			onproblem={problem}
			onchosen={chosen}
		/>
		<PemField
			id="f-key"
			label="Private key (PEM)"
			hint="The key without a passphrase. At most 16 KiB. The private key is stored encrypted and is never shown again."
			bind:value={key}
			bind:el={keyEl}
			bind:this={keyField}
			error={keyError}
			rows={6}
			maxBytes={MAX_KEY}
			onproblem={problem}
			onchosen={chosen}
		/>
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Uploading…' : replacing ? 'Replace certificate' : 'Upload certificate'}</button>
			<a class="button" href={domainPath(ref, name)}>Cancel</a>
		</div>
	</form>
{/if}

<style>
	.form,
	.done {
		max-width: 48rem;
	}
	h2 {
		font-size: 1.125rem;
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
	h2:focus {
		outline: none;
	}
</style>
