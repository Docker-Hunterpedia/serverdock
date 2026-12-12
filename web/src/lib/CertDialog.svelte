<script lang="ts">
	// Add or Replace a stored certificate (plan 0027 D13, mockup 06). The chain is read with certificates.inspect (no key, no
	// step-up) 400 ms after it stops changing, and only when it did change. The private key is never sent until Save, lives
	// only in this component's memory and is wiped when the dialog closes, when the page hides and after every Save. A fresh
	// two-factor code is needed to save.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import PemField from './PemField.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from './api';
	import { MAX_CHAIN, MAX_KEY, NAME_RE, dateOnly, dropped, isWildcard, stepCtx, type Cert, type CertInspect, type CertSaved } from './certs';
	import { mutationMessage } from './services';

	type Props = { onsaved: (out: CertSaved, mode: 'add' | 'replace') => void; onsignedout?: (e: ApiError) => void };
	let { onsaved, onsignedout }: Props = $props();

	let dlg: Dialog | undefined = $state();
	let alerts: Alerts | undefined = $state();
	let mode = $state<'add' | 'replace'>('add');
	let cert: Cert | undefined = $state();
	let name = $state('');
	let chain = $state('');
	let key = $state('');
	let nameError = $state('');
	let chainError = $state('');
	let keyError = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let read: CertInspect | undefined = $state();
	let reading = $state(false);
	let chainEl: HTMLTextAreaElement | undefined = $state();
	let keyEl: HTMLTextAreaElement | undefined = $state();
	let chainField: PemField | undefined = $state();
	let keyField: PemField | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let lastRead = '';
	let readCtrl: AbortController | undefined;

	export function open(m: 'add' | 'replace', c?: Cert) {
		mode = m;
		cert = c;
		name = '';
		reset();
		dlg?.open();
	}
	function reset() {
		chain = '';
		wipeKey();
		read = undefined;
		lastRead = '';
		nameError = chainError = keyError = '';
		summary = null;
		links = [];
		status = '';
		busy = false;
	}
	/** The key text goes: the state, the box and (through the component) the file name. */
	function wipeKey() {
		key = '';
		if (keyEl) keyEl.value = '';
		keyField?.clear();
	}
	function closed() {
		clearTimeout(timer);
		readCtrl?.abort();
		wipeKey();
		chain = '';
		read = undefined;
	}
	onMount(() => {
		addEventListener('pagehide', wipeKey);
		return () => removeEventListener('pagehide', wipeKey);
	});
	onDestroy(() => {
		clearTimeout(timer);
		readCtrl?.abort();
		wipeKey();
	});

	// Read the chain once it settles. Only the chain goes to the server.
	$effect(() => {
		const c = chain;
		clearTimeout(timer);
		if (c.trim() === '') {
			read = undefined;
			lastRead = '';
			return;
		}
		if (c === lastRead) return;
		timer = setTimeout(() => void inspect(c), 400);
	});
	async function inspect(c: string) {
		if (new TextEncoder().encode(c).length > MAX_CHAIN) {
			read = undefined;
			chainError = 'The chain is larger than 32 KiB.';
			return;
		}
		lastRead = c;
		readCtrl?.abort();
		const ctrl = (readCtrl = new AbortController());
		reading = true;
		try {
			const out = await runAction<CertInspect>('certificates.inspect', { chain_pem: c }, ctrl.signal);
			if (ctrl !== readCtrl) return;
			read = out;
			chainError = '';
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			read = undefined;
			if (e instanceof ApiError && e.status === 401) return void onsignedout?.(e);
			chainError = e instanceof ApiError && e.status === 400 ? e.message : 'The chain could not be read. Check it and try again.';
		} finally {
			if (ctrl === readCtrl) reading = false;
		}
	}

	async function stop(msg: string, l: { id: string; text: string }[]) {
		status = '';
		summary = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	/** Which box a refusal is about, from its words (the server sends one message). */
	const aboutKey = (m: string) => /private key|key field|\bkey\b.*(match|passphrase|protect|belong)|^RSA |^ECDSA |^Only RSA/i.test(m);
	const aboutName = (m: string) => /\bname\b/i.test(m) && !/domain name/i.test(m);

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		status = '';
		nameError = chainError = keyError = '';
		const probs: { id: string; text: string }[] = [];
		if (mode === 'add') {
			if (!NAME_RE.test(name.trim())) {
				nameError = name.trim() ? 'Use lowercase letters, digits, dots and dashes, starting and ending with a letter or digit.' : 'Give the certificate a name.';
				probs.push({ id: 'c-name', text: `Name: ${nameError}` });
			}
		}
		if (!chain.trim()) {
			chainError = 'Paste the certificate chain, or choose its file.';
			probs.push({ id: 'c-chain', text: `Certificate chain: ${chainError}` });
		} else if (new TextEncoder().encode(chain).length > MAX_CHAIN) {
			chainError = 'The chain is larger than 32 KiB.';
			probs.push({ id: 'c-chain', text: `Certificate chain: ${chainError}` });
		}
		if (!key.trim()) {
			keyError = 'Paste the private key, or choose its file.';
			probs.push({ id: 'c-key', text: `Private key: ${keyError}` });
		} else if (new TextEncoder().encode(key).length > MAX_KEY) {
			keyError = 'The key is larger than 16 KiB.';
			probs.push({ id: 'c-key', text: `Private key: ${keyError}` });
			wipeKey();
		}
		if (probs.length) return stop(`${probs.length} ${probs.length === 1 ? 'problem' : 'problems'}. The certificate was not saved. Fix ${probs.length === 1 ? 'it' : 'them'} and save again.`, probs);
		summary = null;
		links = [];
		busy = true;
		const target = mode === 'add' ? name.trim() : (cert?.name ?? '');
		status = `Saving ${target}…`;
		stepCtx.why = mode === 'add' ? `to store the certificate ${target}` : `to replace the certificate ${target}`;
		stepCtx.verb = mode === 'add' ? 'Save certificate' : 'Replace certificate';
		try {
			const out = await withStepUp(() => runAction<CertSaved>(mode === 'add' ? 'certificates.add' : 'certificates.replace', { name: target, chain_pem: chain, key_pem: key }));
			// Success: the key and the chain are gone from memory before anything else is said.
			wipeKey();
			chain = '';
			dlg?.close();
			onsaved(out, mode);
		} catch (err) {
			// Whatever happened, the key text goes before anything else is said or thrown.
			wipeKey();
			if (err instanceof Cancelled) {
				keyError = 'Add the private key again.';
				return void (status = 'Cancelled. Nothing was saved. The private key box was emptied for safety: add the key again.');
			}
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return void onsignedout?.(err);
			keyError = 'Add the private key again.';
			const again = { id: 'c-key', text: 'Private key: add the private key again. The box was emptied for safety.' };
			if (err.code === 'network') return void (await stop('Not saved: could not reach the server. Nothing was changed.', [again]));
			if (err.status === 400 || err.status === 409) {
				const l: { id: string; text: string }[] = [];
				if (aboutKey(err.message)) {
					keyError = err.message;
					l.push({ id: 'c-key', text: `Private key: ${err.message} Add the private key again.` });
				} else if (mode === 'add' && aboutName(err.message)) {
					nameError = err.message;
					l.push({ id: 'c-name', text: `Name: ${err.message}` }, again);
				} else {
					chainError = err.message;
					l.push({ id: 'c-chain', text: `Certificate chain: ${err.message}` }, again);
				}
				return void (await stop(mode === 'replace' ? `Not replaced. ${err.message}` : `Not saved: ${err.message}`, l));
			}
			await stop(`The certificate was not saved: ${mutationMessage(err)}`, [again]);
		} finally {
			busy = false;
		}
	}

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

	const lost = $derived(mode === 'replace' && cert && read ? dropped(cert.used_by, read.covers) : []);
	const spoken = (iso: string) => new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });
	const readSentence = $derived(
		read && !reading ? `Certificate read: ${read.sans.length} ${read.sans.length === 1 ? 'name' : 'names'}, ${read.expired ? 'expired' : 'valid until'} ${spoken(read.not_after)}` : ''
	);
	const title = $derived(mode === 'add' ? 'Add a certificate' : `Replace ${cert?.name ?? ''}`);
	const nUsers = $derived(cert?.used_by.length ?? 0);
</script>

<Dialog bind:this={dlg} {title} onclose={closed} wide>
	<form novalidate onsubmit={submit}>
		{#if mode === 'add'}
			<p>Upload it once. Then choose it on any domain it covers.</p>
			<p class="help">
				<strong>Using Cloudflare?</strong> Make an Origin certificate in Cloudflare (SSL/TLS › Origin Server) and set SSL/TLS to <strong>Full (strict)</strong>. Only Cloudflare trusts it, so keep the proxy on (orange cloud) for every domain that uses it, or browsers will reject it. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.
			</p>
		{:else}
			<p>
				Upload the renewed certificate and its key. {nUsers === 0 ? 'No domain uses it yet.' : nUsers === 1 ? 'The domain that uses it switches to it at once.' : `All ${nUsers} domains that use it switch to it at once.`} The old certificate and key are deleted.
			</p>
		{/if}
		<Alerts error={summary} {links} {status} bind:this={alerts} />
		{#if mode === 'add'}
			<Field id="c-name" label="Name" bind:value={name} autocomplete="off" hint="Only for you, to tell certificates apart. Lowercase letters, digits, dots and dashes." error={nameError} />
		{/if}
		<PemField
			id="c-chain"
			label="Certificate chain (PEM)"
			hint="The certificate first, then any intermediates. At most 32 KiB and 5 certificates."
			bind:value={chain}
			bind:el={chainEl}
			bind:this={chainField}
			error={chainError}
			rows={7}
			maxBytes={MAX_CHAIN}
			onproblem={problem}
			onchosen={chosen}
		/>
		<!-- The one live sentence: short, and only when the answer changes. The details below are not a live region. -->
		<div role="status" class="sr" data-testid="chain-read-live">{readSentence}</div>
		<div class="read" data-testid="chain-read">
			{#if reading}
				<p class="hint">Reading the chain…</p>
			{:else if read}
				<h3>{mode === 'replace' ? 'Read from the new chain' : 'Read from the chain'}</h3>
				<dl class="kv">
					<dt>Names</dt>
					<dd>{#each read.sans as s, i (s)}{#if i > 0}{', '}{/if}{s}{#if isWildcard(s)}{' '}<span class="tag">wildcard</span>{/if}{/each}</dd>
					<dt>Issuer</dt>
					<dd>{read.issuer}</dd>
					<dt>Valid</dt>
					<dd>{dateOnly(read.not_before)} to {dateOnly(read.not_after)}{#if cert && mode === 'replace' && cert.not_after}{' '}(was until {dateOnly(cert.not_after)}){/if}</dd>
					<dt>Can be used by</dt>
					<dd>{#if read.covers.length === 0}None of your domains yet{:else}{read.covers.length} of your {read.covers.length === 1 ? 'domain' : 'domains'}: {read.covers.join(', ')}{/if}</dd>
				</dl>
				{#if read.expired}<p><StatusIcon name="error" /> This certificate has expired. Browsers reject it.</p>{/if}
				{#if mode === 'replace' && cert && nUsers > 0}
					{#if lost.length}
						<p><StatusIcon name="error" /> The new certificate doesn't cover {lost.join(', ')}, which {lost.length === 1 ? 'uses' : 'use'} this one. It will be refused.</p>
					{:else}
						<p><StatusIcon name="ok" /> Still covers {nUsers === 1 ? 'the domain' : 'all '}{nUsers === 1 ? '' : nUsers + ' domains'} that {nUsers === 1 ? 'uses' : 'use'} it.</p>
					{/if}
				{/if}
				{#if read.cloudflare_origin}<p><StatusIcon name="info" /> This is a Cloudflare Origin certificate. Keep the orange cloud on for the domains that use it.</p>{/if}
			{/if}
		</div>
		<PemField
			id="c-key"
			label="Private key (PEM)"
			hint="Without a passphrase. At most 16 KiB. Stored encrypted and never shown again, not even to you."
			bind:value={key}
			bind:el={keyEl}
			bind:this={keyField}
			error={keyError}
			rows={5}
			maxBytes={MAX_KEY}
			onproblem={problem}
			onchosen={chosen}
		/>
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : mode === 'add' ? 'Save certificate…' : `Replace for ${nUsers} ${nUsers === 1 ? 'domain' : 'domains'}…`}</button>
			<button type="button" onclick={() => dlg?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.help {
		margin: 0 0 1rem;
		padding: 0.625rem 0.75rem;
		background: var(--soft);
		border: 1px solid var(--line2);
		border-radius: 0.5rem;
		font-size: 0.875rem;
	}
	.read h3 {
		margin: 0.5rem 0 0.25rem;
		font-size: 0.9375rem;
	}
	.tag {
		padding: 0 0.375rem;
		font-size: 0.75rem;
		border: 1px solid var(--line2);
		border-radius: 0.25rem;
	}
</style>
