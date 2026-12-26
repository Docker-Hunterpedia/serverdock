<script lang="ts">
	// A certificate of the panel's internal CA for one domain (plan 0046 G): the app's server makes
	// the key, the panel signs for that one name. "Trusted" is never said: the panel sees no device.
	import { beforeNavigate } from '$app/navigation';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Mark from './Mark.svelte';
	import { ApiError, changedSince, runAction, withStepUp } from './api';
	import { dateOnly, stepCtx } from './certs';
	import type { Domain, DomainChange } from './domains';
	import { DEVICES_ONLY, REVOKE_BEFORE, REVOKE_BOLD, validUntil, zoneHolds, type CA } from './internalca';

	type Props = {
		domain: Domain;
		/** The enrolled server the app is on; empty for this one. */
		server: string;
		cas: CA[];
		say: (text: string) => void;
		fail: (text: string) => void | Promise<void>;
		caught: (e: unknown, prefix: string) => void | Promise<void>;
		changed: () => Promise<void>;
	};
	let { domain, server, cas, say, fail, caught, changed }: Props = $props();

	const where = $derived(server || 'this server');
	const cert = $derived(domain.site_certificate);
	const active = $derived(cas.find((c) => c.state === 'active'));
	/** The authority whose certificate the domain is served with. */
	const signer = $derived(cas.find((c) => c.names?.includes(domain.name)));
	const inZone = $derived(!!active && zoneHolds(active.zones, domain.name));
	const inUse = $derived(!!cert?.internal_ca && domain.source === 'upload' && !domain.certificate_id);
	let busy = $state(false);
	let dialog: ConfirmDialog | undefined = $state();
	// A question is about the domain it names: it does not stay open over another one.
	beforeNavigate(() => dialog?.close());

	const use = $derived.by(() => {
		if (!inUse || !cert?.installed) return undefined;
		const until = cert.not_after ? dateOnly(cert.not_after) : 'a date ServerDock does not know';
		if (cert.state === 'waiting') return { icon: 'warn' as const, symbol: undefined, word: 'Signed, but not in use yet', text: `${cert.reason ?? ''} It ends on ${until}.` };
		if (cert.state === 'not_served') return { icon: 'error' as const, symbol: undefined, word: 'Not in use: ServerDock there is too old', text: cert.reason ?? '' };
		if (cert.not_after && Date.parse(cert.not_after) < Date.now()) return { icon: 'error' as const, symbol: undefined, word: 'Expired', text: `It ended on ${until}. Devices warn.` };
		if (signer && signer.state !== 'active') return { icon: 'warn' as const, symbol: undefined, word: `Signed by the old CA ${signer.name}`, text: `It ends on ${until} and is not renewed. Switch it to the CA in use.` };
		return { icon: undefined, symbol: '✓', word: 'Signed by the internal CA', text: `It ends on ${until}. ServerDock signs a new one 30 days before, if it can reach ${where} then.` };
	});
	// What became of the last try, with its reason, apart from what is in use.
	const last = $derived.by(() => {
		if (cert?.state === 'failed') return { icon: 'error' as const, symbol: undefined, word: 'Not on the server', text: `Why: ${cert.reason ?? 'ServerDock was not told.'}` };
		if (cert?.state !== 'requested') return undefined;
		if (cert.reason) return { icon: 'error' as const, symbol: undefined, word: 'The last certificate was not installed', text: `Why: ${cert.reason}` };
		return { icon: undefined, symbol: '…', word: 'A signing request of your own authority is waiting', text: 'Using the internal CA replaces its key.' };
	});

	async function sign(name: string, fingerprint: string, replace: boolean): Promise<DomainChange | undefined> {
		stepCtx.why = `to sign a certificate for ${name}`;
		stepCtx.verb = 'Sign';
		say(`Asking ${where} for a key and signing…`);
		try {
			return await withStepUp(() => runAction<DomainChange>('domains.use_internal_ca', { name, fingerprint, ...(replace ? { replace: true } : {}) }));
		} catch (e) {
			if (replace || !(e instanceof ApiError) || e.code !== 'site_request_waiting') throw e;
			say('');
			const ok = await dialog?.ask({
				title: `Replace the waiting signing request for ${name}?`,
				lines: ['A certificate signed for that request can then not be installed.'],
				confirm: 'Replace and use the internal CA'
			});
			return ok ? sign(name, fingerprint, true) : undefined;
		}
	}

	async function start(why?: string) {
		if (busy || !active) return;
		// What is signed is what was asked about, whatever the page shows by then.
		const name = domain.name;
		const ca = active;
		const ok = await dialog?.ask({
			title: `Use the internal CA for ${name}?`,
			lines: [...(why ? [why] : []), `${where} makes a new key, and ${ca.name} signs a certificate for ${name} only.`, DEVICES_ONLY, 'You will be asked for a fresh code from your authenticator app.'],
			confirm: 'Use the internal CA'
		});
		if (!ok) return;
		busy = true;
		let changedCA = '';
		try {
			const out = await sign(name, ca.fingerprint, false);
			if (!out) return say('Cancelled. Nothing was changed.');
			await changed();
			say(out.notice || (out.applied ? `${name} is served with a certificate of ${ca.name}.` : `Signed, but not in use yet for ${name}.`));
		} catch (e) {
			await changed();
			changedCA = changedSince(e);
			if (!changedCA) await caught(e, 'Not signed: ');
		} finally {
			busy = false;
		}
		// Another authority signs now: it was read, and is asked about.
		if (changedCA && domain.name === name) await start(changedCA);
	}
</script>

<ConfirmDialog bind:this={dialog} />

<Card id="internal" title="The internal CA" landmark={false} testid="internal-cert">
	<div class="cardtext">
		<p>The internal CA signs for exactly {domain.name}. The key is made on {where} and never leaves it.</p>
		<p>{DEVICES_ONLY}</p>
		{#if use}
			<p data-testid="ica-use"><strong><Mark symbol={use.symbol} icon={use.icon} /> {use.word}.</strong> {use.text}</p>
		{/if}
		{#if last}
			<p data-testid="ica-state"><strong><Mark symbol={last.symbol} icon={last.icon} /> {last.word}.</strong> {last.text}</p>
		{/if}
		{#if signer}
			<p>{REVOKE_BEFORE}<strong>{REVOKE_BOLD}</strong>. {validUntil(signer.not_after)}</p>
		{/if}
		{#if !active}
			<p>There is no internal CA that can sign. <a href="/settings/certificates">Make one in Settings › Certificates</a>.</p>
		{:else if !inZone}
			<p>{domain.name} is outside the zones of {active.name} ({active.zones.join(', ')}).</p>
		{:else}
			<p><button type="button" class="primary" onclick={() => start()} aria-disabled={busy ? 'true' : undefined}>{inUse ? 'Sign a new certificate…' : 'Use the internal CA…'}</button></p>
			<p class="hint">Devices need the root of {active.name}: <a href="/settings/certificates">download it in Settings › Certificates</a>.</p>
		{/if}
	</div>
</Card>

<style>
	.cardtext {
		overflow-wrap: anywhere;
	}
</style>
