<script lang="ts">
	// A certificate of your own authority (plan 0046 D): the key is made on the app's server and
	// never leaves it. This card makes the signing request, takes the signed chain and says which
	// state it is in. What is pasted stays in this component's memory, and a private key in the box
	// is removed at once and never sent.
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Mark from './Mark.svelte';
	import PemField from './PemField.svelte';
	import { ApiError, runAction, withStepUp } from './api';
	import { certNames, holdsPrivateKey } from './certnames';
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

	const where = $derived(server || 'this server');
	const cert = $derived(domain.site_certificate);
	let request: Request | undefined = $state();
	let chain = $state('');
	let chainError: string | undefined = $state();
	let busy = $state(false);
	let dialog: ConfirmDialog | undefined = $state();
	let field: PemField | undefined = $state();

	const names = $derived(chain.trim() ? certNames(chain) : undefined);
	const daysLeft = $derived(cert?.not_after ? Math.floor((Date.parse(cert.not_after) - Date.now()) / 86_400_000) : undefined);
	const shown = $derived.by(() => {
		if (!cert) return undefined;
		const until = cert.not_after ? dateOnly(cert.not_after) : 'a date ServerDock does not know';
		const why = cert.reason ? ` ${cert.reason}` : '';
		switch (cert.state) {
			case 'requested':
				return { icon: undefined, symbol: '…', word: 'Waiting for the signed certificate', text: cert.installed ? `The certificate installed before stays on ${where} (it ends on ${until}).` : `The present certificate serves ${domain.name} until the signed one is installed.` };
			case 'waiting':
				return { icon: 'warn' as const, symbol: undefined, word: 'Installed on the server, but not in use yet', text: cert.reason ?? '' };
			case 'not_served':
				return { icon: 'error' as const, symbol: undefined, word: 'Not in use: ServerDock there is too old', text: cert.reason ?? '' };
			case 'failed':
				return { icon: 'error' as const, symbol: undefined, word: 'Not installed', text: `Why:${why || ' ServerDock was not told.'}` };
			case 'installed':
				if (daysLeft !== undefined && daysLeft < 0) return { icon: 'error' as const, symbol: undefined, word: 'Expired', text: `It ended on ${until}. Visitors are warned. Make a new signing request.` };
				if (daysLeft !== undefined && daysLeft <= 30) return { icon: 'warn' as const, symbol: undefined, word: 'Installed, ends soon', text: `It ends on ${until}. ServerDock cannot renew it: make a new signing request in time.` };
				return { icon: undefined, symbol: '✓', word: 'Installed', text: `It ends on ${until}. ServerDock cannot renew it: you sign a new one before then.` };
			default:
				return { icon: undefined, symbol: '◌', word: 'Unknown', text: '' };
		}
	});

	// A private key is refused here, before anything is sent, and the box is cleared.
	$effect(() => {
		if (!holdsPrivateKey(chain)) return;
		field?.clear();
		chain = '';
		chainError = 'That holds a private key. The box was cleared and nothing was sent. Paste only the certificate and its intermediate certificates.';
		void fail(chainError);
	});

	async function ask(replace: boolean): Promise<Request | undefined> {
		if (replace) {
			const ok = await dialog?.ask({
				title: `Replace the waiting signing request for ${domain.name}?`,
				lines: [`${where} makes a new key. A certificate signed for the earlier request can then not be installed.`],
				confirm: 'Replace the request'
			});
			if (!ok) return undefined;
		}
		stepCtx.why = `to make a signing request for ${domain.name}`;
		stepCtx.verb = 'Make the request';
		say(`Asking ${where} for a signing request…`);
		try {
			return await withStepUp(() => runAction<Request>('certificates.site_request', { name: domain.name, ...(replace ? { replace: true } : {}) }));
		} catch (e) {
			// A request is waiting that the page did not know of.
			if (!replace && e instanceof ApiError && e.code === 'site_request_waiting') return ask(true);
			throw e;
		}
	}

	async function makeRequest() {
		if (busy) return;
		busy = true;
		try {
			const out = await ask(cert?.state === 'requested');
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
		if (!chain.trim()) {
			chainError = 'Paste the signed certificate first.';
			return void (await fail(chainError));
		}
		const ok = await dialog?.ask({
			title: `Install this certificate for ${domain.name}?`,
			lines: [
				names === undefined ? 'The names in it could not be read here. The server checks the certificate before it takes it.' : names.length === 0 ? 'It holds no name.' : `It holds: ${names.join(', ')}.`,
				`${where} keeps it with its key, and serves ${domain.name} with it.`
			],
			confirm: 'Install'
		});
		if (!ok) return;
		busy = true;
		stepCtx.why = `to install the certificate for ${domain.name}`;
		stepCtx.verb = 'Install';
		say(`Installing the certificate on ${where}…`);
		try {
			const out = await withStepUp(() => runAction<DomainChange>('certificates.site_install', { name: domain.name, chain_pem: chain }));
			field?.clear();
			chain = '';
			request = undefined;
			await changed();
			say(out.notice || (out.applied ? `Installed. ${domain.name} is served with it.` : `Saved on ${where}, but not in use yet.`));
		} catch (err) {
			await changed();
			await caught(err, 'Not installed: ');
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
		{#if shown}
			<p data-testid="site-state"><strong><Mark symbol={shown.symbol} icon={shown.icon} /> {shown.word}.</strong> {shown.text}</p>
		{/if}
		<p><button type="button" onclick={makeRequest} aria-disabled={busy ? 'true' : undefined}>{cert ? 'Make a new signing request…' : 'Make a signing request…'}</button></p>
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
			{#if names}<p data-testid="cert-names">The pasted certificate holds: {names.length ? names.join(', ') : 'no name'}.</p>{/if}
			<p><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Install the certificate…</button></p>
		</form>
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
