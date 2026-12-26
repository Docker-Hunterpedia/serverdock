<script lang="ts">
	// A certificate of your own authority (plan 0046 D): the key is made on the app's server and
	// never leaves it. This card makes the signing request, takes the signed chain and says which
	// state it is in. What is pasted stays in this component's memory, and a private key in the box
	// is removed at once and never sent.
	import { beforeNavigate } from '$app/navigation';
	import { tick } from 'svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Mark from './Mark.svelte';
	import PemField from './PemField.svelte';
	import { ApiError, runAction, withStepUp } from './api';
	import { heldText, holdsPrivateKey, pastedCerts } from './certnames';
	import { dateOnly, stepCtx } from './certs';
	import type { Domain, DomainChange } from './domains';

	type Request = { server?: string; csr: string; name: string };
	type Props = {
		domain: Domain;
		/** The enrolled server the app is on; empty for this one. */
		server: string;
		/** Said once, in the page's status region. */
		say: (text: string) => void;
		fail: (text: string) => void | Promise<void>;
		/** A change or a refusal, already worded by the page. */
		caught: (e: unknown, prefix: string) => void | Promise<void>;
		changed: () => Promise<void>;
	};
	let { domain, server, say, fail, caught, changed }: Props = $props();

	// A confirmation that is open names this domain and server: it goes when the page moves on.
	beforeNavigate(() => dialog?.close());
	const where = $derived(server || 'this server');
	const cert = $derived(domain.site_certificate);
	let request: Request | undefined = $state();
	let chain = $state('');
	let chainError: string | undefined = $state();
	let busy = $state(false);
	let makeButton: HTMLButtonElement | undefined = $state();
	let dialog: ConfirmDialog | undefined = $state();
	let field: PemField | undefined = $state();

	const pasted = $derived(chain.trim() ? pastedCerts(chain) : undefined);
	// Two things are said apart (plan 0046 D): what is in use now, and what became of the last
	// request. The domain uses this certificate when no stored one and no automatic one is chosen.
	const chosen = $derived(domain.source === 'upload' && !domain.certificate_id);
	const installed = $derived.by(() => {
		if (!cert?.installed) return undefined;
		const until = cert.not_after ? dateOnly(cert.not_after) : 'a date ServerDock does not know';
		const names = cert.names?.length ? ` It holds: ${cert.names.join(', ')}.` : '';
		const days = cert.not_after ? Math.floor((Date.parse(cert.not_after) - Date.now()) / 86_400_000) : undefined;
		const expired = days !== undefined && days < 0;
		if (cert.internal_ca) return { icon: undefined, symbol: '◌', word: 'From the internal CA', text: `The certificate on ${where} now is signed by the internal CA of this panel, not by an authority of yours. Installing one of yours replaces it.` };
		if (!chosen) return { icon: undefined, symbol: '◌', word: 'Not in use', text: `${where} keeps the certificate installed before (${expired ? 'it ended' : 'it ends'} on ${until}). ${domain.name} is not served with it.${names}` };
		if (cert.state === 'waiting') return { icon: 'warn' as const, symbol: undefined, word: 'Installed on the server, but not in use yet', text: `${cert.reason ?? ''} It ${expired ? 'ended' : 'ends'} on ${until}.${names}` };
		if (cert.state === 'not_served') return { icon: 'error' as const, symbol: undefined, word: 'Not in use: ServerDock there is too old', text: `${cert.reason ?? ''}${names}` };
		if (expired) return { icon: 'error' as const, symbol: undefined, word: 'Expired', text: `It ended on ${until}. Visitors are warned. Make a new signing request.${names}` };
		if (days !== undefined && days <= 30) return { icon: 'warn' as const, symbol: undefined, word: 'Installed, ends soon', text: `It ends on ${until}. ServerDock cannot renew it: make a new signing request in time.${names}` };
		return { icon: undefined, symbol: '✓', word: 'Installed', text: `It ends on ${until}. ServerDock cannot renew it: you sign a new one before then.${names}` };
	});
	const asked = $derived.by(() => {
		if (!cert) return undefined;
		if (cert.state === 'failed') return { icon: 'error' as const, symbol: undefined, word: 'Not on the server', text: `Why: ${cert.reason ?? 'ServerDock was not told.'}` };
		if (cert.state !== 'requested') return undefined;
		if (cert.reason) return { icon: 'error' as const, symbol: undefined, word: 'The last certificate was not installed', text: `Why: ${cert.reason} The signing request still waits: paste the right certificate, or make a new request.` };
		return { icon: undefined, symbol: '…', word: 'Waiting for the signed certificate', text: cert.installed ? '' : `The present certificate serves ${domain.name} until the signed one is installed.` };
	});

	// A private key is refused here, before anything is sent, and the box is cleared.
	$effect(() => {
		if (!holdsPrivateKey(chain)) return;
		field?.clear();
		chain = '';
		chainError = 'That holds a private key. The box was cleared and nothing was sent. Paste only the certificate and its intermediate certificates.';
		void fail(chainError);
	});

	async function ask(replace: boolean, name: string, on: string): Promise<Request | undefined> {
		if (replace) {
			const ok = await dialog?.ask({
				title: `Replace the waiting signing request for ${name}?`,
				lines: [`${on} makes a new key. A certificate signed for the earlier request can then not be installed.`],
				confirm: 'Replace the request'
			});
			if (!ok) return undefined;
		}
		stepCtx.why = `to make a signing request for ${name}`;
		stepCtx.verb = 'Make the request';
		say(`Asking ${on} for a signing request…`);
		try {
			return await withStepUp(() => runAction<Request>('certificates.site_request', { name, ...(replace ? { replace: true } : {}) }));
		} catch (e) {
			// A request is waiting that the page did not know of.
			if (!replace && e instanceof ApiError && e.code === 'site_request_waiting') return ask(true, name, on);
			throw e;
		}
	}

	async function makeRequest() {
		if (busy) return;
		busy = true;
		try {
			const out = await ask(cert?.state === 'requested', domain.name, where);
			if (!out) return;
			request = out;
			await changed();
			say(`The signing request for ${out.name} is ready below. Nothing changed for visitors.`);
		} catch (e) {
			await caught(e, 'No signing request was made: ');
		} finally {
			busy = false;
		}
	}

	async function copy() {
		if (!request) return;
		say('');
		try {
			await navigator.clipboard.writeText(request.csr);
			say('Copied the signing request.');
		} catch {
			await fail('Could not copy: select the text and copy it yourself.');
		}
	}

	function download() {
		if (!request) return;
		const url = URL.createObjectURL(new Blob([request.csr], { type: 'application/pkcs10' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = `${request.name.replace('*', '_')}.csr`;
		a.click();
		URL.revokeObjectURL(url);
	}

	async function install(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		chainError = undefined;
		// What is confirmed here is what is sent: the box can change while the dialogs are open.
		const sent = chain;
		if (!sent.trim()) {
			chainError = 'Paste the signed certificate first.';
			return void (await fail(chainError));
		}
		// What the dialog names is what is sent, and what the result is about.
		const name = domain.name;
		const on = where;
		const ok = await dialog?.ask({
			title: `Install this certificate for ${name}?`,
			lines: [
				pasted ? `It holds: ${heldText(pasted)}` : 'The names in it could not be read here. The server checks the certificate before it takes it.',
				`${on} keeps it with its key, and serves ${name} with it.`
			],
			confirm: 'Install'
		});
		if (!ok) return;
		busy = true;
		stepCtx.why = `to install the certificate for ${name}`;
		stepCtx.verb = 'Install';
		say(`Installing the certificate on ${on}…`);
		try {
			const out = await withStepUp(() => runAction<DomainChange>('certificates.site_install', { name, chain_pem: sent }));
			field?.clear();
			chain = '';
			request = undefined;
			await changed();
			say(out.notice || (out.applied ? `Installed. ${name} is served with it.` : `Saved on ${on}, but not in use yet.`));
		} catch (err) {
			await changed();
			await caught(err, 'Not installed: ');
		} finally {
			busy = false;
		}
	}

	async function remove() {
		if (busy) return;
		// What the dialog names is what is sent, and what the result is about.
		const name = domain.name;
		const on = where;
		const ok = await dialog?.ask({
			title: `Remove the certificate and its key from ${on}?`,
			lines: [`The key cannot be brought back: a certificate that was signed for it cannot be installed again. To use your own authority for ${name} later, make a new signing request.`],
			confirm: 'Remove',
			danger: true
		});
		if (!ok) return;
		busy = true;
		stepCtx.why = `to remove the certificate of ${name}`;
		stepCtx.verb = 'Remove';
		say(`Removing the certificate from ${on}…`);
		try {
			await withStepUp(() => runAction<DomainChange>('certificates.site_install', { name, remove: true }));
			request = undefined;
			await changed();
			say(`The certificate and its key were removed from ${on}.`);
			// The button that was pressed is gone with the certificate.
			await tick();
			makeButton?.focus();
		} catch (err) {
			await changed();
			await caught(err, 'Not removed: ');
		} finally {
			busy = false;
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />

<Card id="own" title="Your own authority" landmark={false} testid="site-cert">
	<div class="cardtext">
		<p>The private key is made on {where} and never leaves it, so a certificate that was bought together with its key cannot be used {server ? 'here' : 'this way (add it as a stored certificate instead)'}.</p>
		<p class="hint">Removing the domain{server ? ' or revoking the server' : ''} leaves a working key and certificate on {where} until the certificate ends. If a server was taken over, revoke the certificate at your own authority.</p>
		{#if installed}
			<p data-testid="site-use"><strong><Mark symbol={installed.symbol} icon={installed.icon} /> {installed.word}.</strong> {installed.text}</p>
		{/if}
		{#if asked}
			<p data-testid="site-state"><strong><Mark symbol={asked.symbol} icon={asked.icon} /> {asked.word}.</strong> {asked.text}</p>
		{/if}
		<p><button type="button" bind:this={makeButton} onclick={makeRequest} aria-disabled={busy ? 'true' : undefined}>{cert ? 'Make a new signing request…' : 'Make a signing request…'}</button></p>
		{#if request}
			<div data-testid="csr">
				<p>ServerDock read one name out of this request: <strong>{request.name}</strong>. Check that your authority signs this name and no other.</p>
				<div class="field">
					<label for="csr-text">Signing request</label>
					<textarea id="csr-text" rows="8" readonly value={request.csr} spellcheck="false"></textarea>
				</div>
				<p class="btns"><button type="button" onclick={copy}>Copy<span class="sr"> the signing request</span></button> <button type="button" onclick={download}>Download<span class="sr"> the signing request</span></button></p>
				<p>Have your authority sign it as a web server certificate for {request.name}. Then paste what you get back below: the certificate first, then any intermediate certificates.</p>
			</div>
		{:else if cert?.state === 'requested'}
			<p class="hint">The signing request is not kept here. If you no longer have it, make a new one; that replaces the key.</p>
		{/if}
	</div>
	{#if cert}
		<form novalidate onsubmit={install} class="cardtext">
			<PemField bind:this={field} bind:value={chain} id="site-chain" label="Signed certificate and intermediates" hint="PEM. No private key." maxBytes={64 * 1024} error={chainError} onproblem={(m) => void fail(m)} />
			{#if pasted}<p data-testid="cert-names">The pasted certificate holds: {heldText(pasted)}</p>{/if}
			<p><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Install the certificate…</button></p>
		</form>
		<!-- Not while the domain uses it: the server refuses that. -->
		{#if !(chosen && cert.installed)}
			<div class="cardtext">
				<p><button type="button" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Remove the certificate and its key from {where}…</button></p>
			</div>
		{/if}
	{/if}
</Card>

<style>
	textarea {
		display: block;
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		font-size: 0.8125rem;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	.btns {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.cardtext {
		overflow-wrap: anywhere;
	}
</style>
