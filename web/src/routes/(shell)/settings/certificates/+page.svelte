<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import Empty from '../../../../lib/Empty.svelte';
	import Card from '../../../../lib/Card.svelte';
	// Settings > Certificates (plan 0027 D13, mockup 06): the certificates you upload yourself. A domain can use any one whose
	// names cover it. Let's Encrypt certificates are made on each domain and are not listed. The private key is write-only: no
	// page here can show or download it.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import CertDialog from '../../../../lib/CertDialog.svelte';
	import InternalCA from '../../../../lib/InternalCA.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import { certStatus, dateOnly, dateOrUnknown, isWildcard, usedByCount, worstCert, type Cert } from '../../../../lib/certs';
	import { loadErrorMessage } from '../../../../lib/services';

	let certs: Cert[] | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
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
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
	});

	const worst = $derived(certs ? worstCert(certs) : undefined);
	const signedOut = (e: ApiError) => void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
	async function saved(out: { certificate: Cert; notice?: string; warnings?: string[] }) {
		status = `Saved ${out.certificate.name}. ${out.notice ?? 'A domain can now use it.'}`.trim();
		await load();
	}
	const shown = (c: Cert) => c.covers.slice(0, 3);

	// The internal CA's section is below the stored certificates, so what waits there is said up here.
	let caWaits = $state(false);
	function toCA(e: MouseEvent) {
		e.preventDefault();
		document.getElementById('ica-title')?.focus();
	}
</script>

<SettingsSection section="Certificates" description="Certificates you upload yourself. A domain can use any certificate whose names cover it. Let's Encrypt certificates are made and renewed on each domain, so they aren't listed here." />
<Alerts {error} {status} />
{#if caWaits}
	<p class="strip"><StatusIcon name="warn" /> <a href="#ica-title" onclick={toCA}>The internal CA waits for your confirmation.</a></p>
{/if}
<CertDialog bind:this={add} onsaved={saved} onsignedout={signedOut} />

{#if error}
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if certs === undefined}
	<p class="note">Loading the certificates…</p>
{:else}
	{#if certs.length === 0}
		<Empty icon="lock" testid="certificates-empty">
			<h2 id="empty-title">No certificates yet</h2>
			<p>Most domains don't need one: ServerDock gets a free Let's Encrypt certificate for each domain on its own. Add one here if you use Cloudflare's proxy with Full (strict), or your company gives you certificates.</p>
			<p><button type="button" class="primary" onclick={() => add?.open('add')}>Add certificate</button></p>
		</Empty>
	{:else}
		{#if worst}
			{const w = $derived(certStatus(worst))}
			<p class="strip" data-testid="cert-strip">
				<StatusIcon name={w.icon} />
				<span><strong>{worst.name}</strong> {worst.state === 'expired' ? 'has expired' : `expires in ${worst.days_left} ${worst.days_left === 1 ? 'day' : 'days'}`} and is used by {usedByCount(worst.used_by.length).toLowerCase()}.{#if worst.cloudflare_origin}{' '}Cloudflare doesn't remind you.{/if} <a href="/settings/certificates/{encodeURIComponent(worst.name)}">Open {worst.name}</a> to replace it.</span>
			</p>
		{/if}
		<Card id="stored" title="Stored certificates">
			{#snippet actions()}
				<button type="button" class="primary" onclick={() => add?.open('add')}>Add certificate</button>
			{/snippet}
		<ResponsiveTable
			hideCaption
			caption="Stored certificates, {certs.length} in all"
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'covers', label: 'Covers', phone: 'detail' },
				{ key: 'issuer', label: 'Issuer', phone: 'row' },
				{ key: 'expires', label: 'Expires', phone: 'row' },
				{ key: 'used', label: 'Used by', phone: 'row' },
				{ key: 'status', label: 'Status', phone: 'state' }
			]}
			rows={certs}
			rowKey={(c) => c.id}
			rowLabel={(c) => c.name}
			empty="No certificates."
		>
			{#snippet phone(c)}
				{const s = $derived(certStatus(c))}
				<Line facts={[c.covers.length ? shown(c).join(', ') + (c.covers.length > 3 ? ` and ${c.covers.length - 3} more` : '') : c.sans.slice(0, 3).join(', '), c.issuer, `expires ${dateOrUnknown(c.not_after)}`, c.used_by.length === 0 ? 'no domain uses it' : c.used_by.length <= 3 ? `used by ${c.used_by.join(', ')}` : usedByCount(c.used_by.length)]}>
					{#snippet name()}<a href="/settings/certificates/{encodeURIComponent(c.name)}">{c.name}</a>{/snippet}
					{#snippet badge()}<span><StatusIcon name={s.icon} /> {s.text}</span>{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(c, key)}
				{#if key === 'name'}<a href="/settings/certificates/{encodeURIComponent(c.name)}">{c.name}</a>
				{:else if key === 'covers'}{#each shown(c) as s, i (s)}{#if i > 0}{', '}{/if}{s}{#if isWildcard(s)}{' '}<span class="tag">wildcard</span>{/if}{/each}{#if c.covers.length > 3}{' '}and {c.covers.length - 3} more{/if}{#if c.covers.length === 0}{c.sans.slice(0, 3).join(', ')}{/if}
				{:else if key === 'issuer'}{c.issuer}
				{:else if key === 'expires'}<span class="nw">{dateOrUnknown(c.not_after)}</span>
				{:else if key === 'used'}{#if c.used_by.length === 0}No domain{:else if c.used_by.length <= 3}{c.used_by.join(', ')}{:else}{usedByCount(c.used_by.length)}{/if}
				{:else}{const s = $derived(certStatus(c))}<span class="nowrap"><StatusIcon name={s.icon} /> {s.text}</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
		</Card>
	{/if}
{/if}
<InternalCA {signedOut} bind:waiting={caWaits} />

<style>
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
		border: 1px solid var(--line-2);
		border-radius: 0.25rem;
	}
	.nowrap {
		white-space: nowrap;
	}
</style>
