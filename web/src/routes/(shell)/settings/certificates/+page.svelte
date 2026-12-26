<script lang="ts">
	// Settings > Certificates (plan 0027 D13, mockup 06): the certificates you upload yourself. A domain can use any one whose
	// names cover it. Let's Encrypt certificates are made on each domain and are not listed. The private key is write-only: no
	// page here can show or download it.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import CertDialog from '../../../../lib/CertDialog.svelte';
	import InternalCA from '../../../../lib/InternalCA.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { ApiError, runAction, setStepUpHandler, signedOutReason } from '../../../../lib/api';
	import { certStatus, dateOnly, dateOrUnknown, isWildcard, stepCtx, usedByCount, worstCert, type Cert } from '../../../../lib/certs';
	import { loadErrorMessage } from '../../../../lib/services';

	let certs: Cert[] | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let add: CertDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<{ certificates: Cert[] }>('certificates.list', {}, c.signal);
			if (c !== ctrl) return;
			certs = out.certificates;
			error = null;
			if (announce) status = `Updated. ${out.certificates.length} stored ${out.certificates.length === 1 ? 'certificate' : 'certificates'}.`;
		} catch (e) {
			if (c !== ctrl) return;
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

	const worst = $derived(certs ? worstCert(certs) : undefined);
	const signedOut = (e: ApiError) => void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
	async function saved(out: { certificate: Cert; notice?: string; warnings?: string[] }) {
		status = `Saved ${out.certificate.name}. ${out.notice ?? 'A domain can now use it.'}`.trim();
		await load();
	}
	const shown = (c: Cert) => c.covers.slice(0, 3);

	// What the internal CA's section says goes to the page's own two regions, and takes focus:
	// the button that asked may be gone.
	let problem: string | null = $state(null);
	async function say(text: string) {
		problem = null;
		status = text;
		await tick();
		alerts?.focusStatus();
	}
	async function fail(text: string) {
		status = '';
		problem = text;
		await tick();
		alerts?.focus();
	}
</script>

<SettingsSection section="Certificates" description="Certificates you upload yourself. A domain can use any certificate whose names cover it. Let's Encrypt certificates are made and renewed on each domain, so they aren't listed here." />
<Alerts error={error ?? problem} {status} bind:this={alerts} />
<StepUpDialog bind:this={stepUp} />
<CertDialog bind:this={add} onsaved={saved} onsignedout={signedOut} />

{#if error}
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if certs === undefined}
	<p class="note">Loading the certificates…</p>
{:else}
	<div class="toolbar"><button type="button" class="primary" onclick={() => add?.open('add')}>Add certificate</button></div>
	{#if certs.length === 0}
		<section class="empty" aria-labelledby="empty-title" data-testid="certificates-empty">
			<h2 id="empty-title">No certificates yet</h2>
			<p>Most domains don't need one: ServerDock gets a free Let's Encrypt certificate for each domain on its own. Add one here if you use Cloudflare's proxy with Full (strict), or your company gives you certificates.</p>
		</section>
	{:else}
		{#if worst}
			{@const w = certStatus(worst)}
			<p class="strip" data-testid="cert-strip">
				<StatusIcon name={w.icon} />
				<span><strong>{worst.name}</strong> {worst.state === 'expired' ? 'has expired' : `expires in ${worst.days_left} ${worst.days_left === 1 ? 'day' : 'days'}`} and is used by {usedByCount(worst.used_by.length).toLowerCase()}.{#if worst.cloudflare_origin}{' '}Cloudflare doesn't remind you.{/if} <a href="/settings/certificates/{encodeURIComponent(worst.name)}">Open {worst.name}</a> to replace it.</span>
			</p>
		{/if}
		<ResponsiveTable
			caption="Stored certificates, {certs.length} in all"
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'covers', label: 'Covers' },
				{ key: 'issuer', label: 'Issuer' },
				{ key: 'expires', label: 'Expires' },
				{ key: 'used', label: 'Used by' },
				{ key: 'status', label: 'Status' }
			]}
			rows={certs}
			rowKey={(c) => c.id}
			rowLabel={(c) => c.name}
			empty="No certificates."
		>
			{#snippet cell(c, key)}
				{#if key === 'name'}<a href="/settings/certificates/{encodeURIComponent(c.name)}">{c.name}</a>
				{:else if key === 'covers'}{#each shown(c) as s, i (s)}{#if i > 0}{', '}{/if}{s}{#if isWildcard(s)}{' '}<span class="tag">wildcard</span>{/if}{/each}{#if c.covers.length > 3}{' '}and {c.covers.length - 3} more{/if}{#if c.covers.length === 0}{c.sans.slice(0, 3).join(', ')}{/if}
				{:else if key === 'issuer'}{c.issuer}
				{:else if key === 'expires'}<span class="nw">{dateOrUnknown(c.not_after)}</span>
				{:else if key === 'used'}{#if c.used_by.length === 0}No domain{:else if c.used_by.length <= 3}{c.used_by.join(', ')}{:else}{usedByCount(c.used_by.length)}{/if}
				{:else}{@const s = certStatus(c)}<span class="nowrap"><StatusIcon name={s.icon} /> {s.text}</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	{/if}
{/if}
<InternalCA {say} {fail} {signedOut} />

<style>
	.toolbar {
		margin: 0.5rem 0 1rem;
	}
	.empty {
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		padding: 1rem 1.125rem;
		background: var(--soft);
		max-width: 44rem;
	}
	.strip {
		display: flex;
		gap: 0.5rem;
		align-items: flex-start;
		margin: 0 0 1rem;
		padding: 0.75rem 0.875rem;
		background: var(--surface);
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.strip :global(.status-icon) {
		margin-top: 0.2rem;
	}
	.tag {
		padding: 0 0.375rem;
		font-size: 0.75rem;
		border: 1px solid var(--line2);
		border-radius: 0.25rem;
	}
	.nowrap {
		white-space: nowrap;
	}
</style>
