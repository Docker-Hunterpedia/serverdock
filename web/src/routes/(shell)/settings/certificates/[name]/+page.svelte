<script lang="ts">
	// Settings > Certificates > one certificate (plan 0027 D13, mockup 06 §3): the facts, the domains that use it, Replace and
	// Delete. Delete is refused while a domain uses the certificate: the button is aria-disabled and stays focusable, with the
	// reason as its description. When it is unused it asks for confirmation, then a fresh two-factor code.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import CertDialog from '../../../../../lib/CertDialog.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../lib/ConfirmDialog.svelte';
	import SettingsSection from '../../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../../lib/api';
	import { certStatus, dateOnly, isWildcard, stepCtx, type Cert } from '../../../../../lib/certs';
	import { domainPath, stateMark, type Domain } from '../../../../../lib/domains';
	import { loadErrorMessage, mutationMessage } from '../../../../../lib/services';
	import { absolute } from '../../../../../lib/time';

	const name = $derived(page.params.name ?? '');
	let cert: Cert | undefined = $state();
	let users: { domain: Domain }[] = $state([]);
	let error: string | null = $state(null);
	let status = $state('');
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let replace: CertDialog | undefined = $state();
	let busy = $state(false);
	let ctrl: AbortController | undefined;

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<{ certificate: Cert; domains: { domain: Domain }[] }>('certificates.get', { name }, c.signal);
			if (c !== ctrl) return;
			cert = out.certificate;
			users = out.domains;
			error = null;
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof ApiError && e.status === 404) {
				error = `There is no stored certificate named ${name}.`;
				cert = undefined;
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = msg;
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

	const signedOut = (e: ApiError) => void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
	const st = $derived(cert ? certStatus(cert) : undefined);
	const inUse = $derived((cert?.used_by.length ?? 0) > 0);
	const reason = $derived(inUse && cert ? `You can't delete it while domains use it. Switch ${cert.used_by.join(' and ')} to another certificate or to Let's Encrypt first.` : '');

	async function saved(out: { certificate: Cert; notice?: string; switched?: number; warnings?: string[] }) {
		status = `Replaced ${out.certificate.name}. ${out.notice ?? (out.switched ? `${out.switched} ${out.switched === 1 ? 'domain uses' : 'domains use'} the new certificate.` : '')}`.trim();
		await load();
		await tick();
		alerts?.focusStatus();
	}

	async function remove() {
		if (!cert || busy) return;
		if (inUse) return void (status = reason);
		const ok = await confirm?.ask({
			title: `Delete ${cert.name}?`,
			lines: ['No domain uses it. The certificate and its private key are deleted from this server, and can\'t be brought back. Keep your own copy if you might need it.'],
			confirm: 'Delete certificate…',
			danger: true
		});
		if (!ok) return void (status = `Cancelled. ${cert.name} was not deleted.`);
		busy = true;
		stepCtx.why = `to delete the certificate ${cert.name}`;
		stepCtx.verb = 'Delete certificate';
		try {
			await withStepUp(() => runAction('certificates.delete', { name: cert!.name }, undefined, cert!.name));
			await goto('/settings/certificates');
		} catch (e) {
			if (e instanceof Cancelled) return void (status = 'Cancelled. Nothing was deleted.');
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return signedOut(e);
			error = `Not deleted: ${mutationMessage(e)}`;
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
</script>

<SettingsSection section="Certificates" sectionHref="/settings/certificates" sub={name} />
<Alerts {error} {status} bind:this={alerts} />
<StepUpDialog bind:this={stepUp} />
<ConfirmDialog bind:this={confirm} />
<CertDialog bind:this={replace} onsaved={saved} onsignedout={signedOut} />

{#if error && !cert}
	<p><a href="/settings/certificates">Back to Certificates</a></p>
{:else if !cert}
	<p class="note">Loading…</p>
{:else}
	<p class="state" data-testid="cert-state">{#if st}<StatusIcon name={st.icon} /> {st.text}{#if cert.not_after}{' '}({dateOnly(cert.not_after)}){/if}{/if}</p>
	<div class="actions"><button type="button" onclick={() => replace?.open('replace', cert)}>Replace with a renewed certificate…</button></div>
	<div class="stack">
		<Card id="facts" title="Certificate">
			<dl class="kv">
				<dt>Covers</dt>
				<dd>{#each cert.sans as s, i (s)}{#if i > 0}{', '}{/if}{s}{#if isWildcard(s)}{' '}<span class="tag">wildcard</span>{/if}{/each}</dd>
				<dt>Issuer</dt>
				<dd>{cert.issuer}</dd>
				<dt>Valid</dt>
				<dd>{#if cert.not_after}{dateOnly(cert.not_before)} to {dateOnly(cert.not_after)}{:else}Unknown{/if}</dd>
				<dt>Fingerprint (SHA-256)</dt>
				<dd><code>{cert.sha256}</code></dd>
				<dt>Private key</dt>
				<dd>Stored encrypted. It can't be shown or downloaded.</dd>
				<dt>Added</dt>
				<dd>{absolute(cert.uploaded_at)}{#if cert.moved_from}{' '}(uploaded earlier for {cert.moved_from}){/if}</dd>
			</dl>
		</Card>
		<Card id="users" title={cert.used_by.length === 0 ? 'Used by no domain' : `Used by ${cert.used_by.length} ${cert.used_by.length === 1 ? 'domain' : 'domains'}`}>
			{#if users.length === 0}
				<p>No domain uses it yet. Open a domain and choose it under Certificate.</p>
			{:else}
				<ul class="plain" role="list">
					{#each users as u (u.domain.name)}
						{@const m = stateMark(u.domain)}
						<li>
							<a href={domainPath(u.domain.service, u.domain.name)}>{u.domain.name}</a>:
							{#if m.icon}<StatusIcon name={m.icon} />{:else if m.symbol}<span aria-hidden="true">{m.symbol}</span>{/if} {m.word}
						</li>
					{/each}
				</ul>
				<p class="hint">To use another certificate on a domain, open the domain.</p>
			{/if}
		</Card>
		<Card id="delete" title="Delete this certificate">
			<p id="del-reason" class="hint">{inUse ? reason : 'No domain uses it. Deleting removes the certificate and its private key from this server.'}</p>
			<div class="actions"><button type="button" onclick={remove} aria-disabled={inUse || busy ? 'true' : undefined} aria-describedby="del-reason">Delete…</button></div>
		</Card>
	</div>
{/if}

<style>
	.state {
		display: flex;
		gap: 0.375rem;
		align-items: center;
		margin: 0 0 0.75rem;
		font-weight: 600;
	}
	.plain {
		list-style: none;
		padding: 0;
		margin: 0 0 0.5rem;
	}
	.plain li {
		margin: 0 0 0.375rem;
	}
	.tag {
		padding: 0 0.375rem;
		font-size: 0.75rem;
		border: 1px solid var(--line2);
		border-radius: 0.25rem;
	}
</style>
