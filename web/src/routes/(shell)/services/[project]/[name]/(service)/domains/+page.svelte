<script lang="ts">
	import Line from '../../../../../../../lib/Line.svelte';
	import RefreshButton from '../../../../../../../lib/RefreshButton.svelte';
	import Mark from '../../../../../../../lib/Mark.svelte';
	// Service > Domains (plan 0006 step 12, UI item 1): the domains of one service with their
	// HTTPS state. Loaded on navigation and by Refresh, and polled only while a domain is
	// "Setting up" and the page is visible (DomainWatch): one status region, no focus moves.
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import RecordResult from '../../../../../../../lib/RecordResult.svelte';
	import type { RecordResultOut } from '../../../../../../../lib/dns';
	import DomainState from '../../../../../../../lib/DomainState.svelte';
	import SiteRules from '../../../../../../../lib/SiteRules.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import { runAction } from '../../../../../../../lib/api';
	import { DomainWatch } from '../../../../../../../lib/domainwatch.svelte';
	import { certificateText, domainPath, domainsPath, recordsHint, retryAvailable, stateSub, absoluteUTC, splitHeading, type Domain, type DomainChange } from '../../../../../../../lib/domains';
	import { takeDomainNotice, takeRecordResult } from '../../../../../../../lib/domainflow.svelte';
	import { isAdmin } from '../../../../../../../lib/me.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { DOCS_URL, appAddress, breakable } from '../../../../../../../lib/services';
	import { builtHere } from '../../../../../../../lib/versions';

	const ctx = useService();
	const watch = new DomainWatch();
	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	let said = '';

	const columns = [
		{ key: 'domain', label: 'Domain' },
		{ key: 'https', label: 'HTTPS', phone: 'state' },
		{ key: 'cert', label: 'Certificate', phone: 'row' },
		{ key: 'dns', label: 'DNS', phone: 'row' },
		{ key: 'details', label: 'Details', phone: 'action' }
	];

	/** A poll's line goes to the status region only: it never clears an alert that is standing. */
	async function speak(text: string) {
		ctx.status = '';
		await tick();
		ctx.status = text;
	}
	// The alert that says a load failed (and only that one) goes when a load works again.
	let loadMsg: string | null = null;
	watch.announce = (t) => void speak(t);
	// A failed first load, started by the user, focuses the alert; a failed poll never moves focus (the alert is set in place).
	watch.fail = (m, focus) => {
		loadMsg = m;
		if (focus) void ctx.alert(m);
		else {
			ctx.status = '';
			ctx.error = m;
			ctx.links = [];
		}
	};
	watch.recovered = () => {
		const was = loadMsg;
		loadMsg = null;
		if (was === null || ctx.error !== was) return; // an action's alert stays
		ctx.error = null;
		ctx.links = [];
		void speak('Status is up to date.');
	};
	watch.onStopped = () => void speak('Not checking any more. A domain is still setting up. Use Refresh to check again.');
	let rules: SiteRules | undefined = $state();
	/** What removing a domain left at Cloudflare. */
	let removed: RecordResultOut | undefined = $state();
	ctx.extraRefresh = () => {
		void watch.refresh(true);
		void rules?.load();
	};
	onDestroy(() => {
		watch.destroy();
		ctx.extraRefresh = undefined;
	});
	$effect(() => {
		const r = ref;
		untrack(() => {
			if (r === said) return;
			said = r;
			watch.destroy();
			watch.open(r);
			// A message left by the page that sent us here (a domain was added), said once in the page's one status region.
			const n = takeDomainNotice();
			if (n) ctx.say(n);
			removed = takeRecordResult();
		});
	});

	const svc = $derived(ctx.service);
	const rows = $derived(watch.domains);
	const nameOf = (d: Domain) => d.unicode || d.name;
	const needsUpload = (d: Domain) => d.source === 'upload' && (d.code === 'byo_waiting' || d.code === 'cert_key_lost' || d.code === 'cert_put_refused');

	async function retry(d: Domain) {
		const end = ctx.begin(`Trying again for ${d.name}…`);
		if (!end) return;
		try {
			const out = await runAction<DomainChange>('domains.retry', { name: d.name });
			await watch.changed();
			ctx.say(out.applied ? `Trying again for ${d.name}. It shows Setting up HTTPS until Let's Encrypt answers.` : out.notice || `Saved, but not applied yet for ${d.name}.`);
		} catch (e) {
			await ctx.fail(e);
		} finally {
			end();
		}
	}
</script>

{#if removed}<RecordResult result={removed} />{/if}

<Card id="domains" title="Domains" subpage>
	{#snippet actions()}{#if isAdmin()}<a class="button primary" href="{domainsPath(ref)}/new">Add domain</a>{/if}{/snippet}
	{#if !isAdmin()}<p class="hint">Adding and changing domains needs an administrator.</p>{/if}

	<p class="hint">HTTPS is automatic. A certificate or DNS problem never takes a running app down; it shows here as “Needs action”.</p>

	{#if watch.loadError && watch.list}
		<p class="note" data-testid="domains-unknown"><span aria-hidden="true">◌</span> Status unknown: could not check again. What is shown may be out of date.</p>
	{:else if watch.stopped}
		<p class="note" data-testid="polling-stopped">Not checking any more. A domain is still setting up, so the list may be out of date.</p>
	{/if}
	{#if watch.stopped || (watch.loadError && watch.list)}
		<div class="toolbar"><RefreshButton onclick={() => watch.refresh(true)} /></div>
	{/if}

	{#if !watch.list}
		{#if watch.loadError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the domains. <button type="button" onclick={() => watch.refresh(true)}>Try again</button></p>
		{:else}
			<p class="note">Loading the domains…</p>
		{/if}
	{:else if rows.length === 0}
		<div class="unknown-note cardtext" data-testid="domains-empty">
			<h3>No domains yet</h3>
			{#if !isAdmin()}
				<p>An administrator can add one{svc?.public_port ? `; the service is reachable at ${appAddress(svc.public_port)}` : ''}.</p>
			{:else}
				{#if svc?.public_port}
					<p>This service is reachable at <code>{appAddress(svc.public_port)}</code>. Add a domain to serve it on its own name over HTTPS.</p>
				{:else}
					<p>Add a domain to serve this service on its own name over HTTPS.</p>
				{/if}
				<p>Point the domain at this server first: {recordsHint()}. ServerDock then gets a free certificate from Let's Encrypt and renews it.</p>
			{/if}
			<p><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read about domains and HTTPS (opens the website)</a></p>
			{#if isAdmin()}<p><a class="primary" href="{domainsPath(ref)}/new">Add domain</a></p>{/if}
		</div>
	{:else}
		<ResponsiveTable caption="Domains of {ctx.name}" hideCaption {columns} {rows} rowKey={(r: Domain) => r.name} rowLabel={(r: Domain) => r.name} empty="No domains.">
			{#snippet phone(d: Domain)}
				{const c = $derived(certificateText(d))}
				{const dh = $derived(d.dns ? splitHeading(d.dns.message.heading, d.dns.message.code) : undefined)}
				<Line facts={[d.primary && 'Primary', d.redirect_to && `sends visitors to ${d.redirect_to}`, c.main, c.sub, dh ? `DNS: ${dh.word}` : 'DNS not checked', d.unicode && `ASCII: ${d.name}`]}>
					{#snippet name()}<a href={domainPath(ref, d.name)}><code>{nameOf(d)}</code></a>{/snippet}
					{#snippet badge()}<DomainState domain={d} badge />{/snippet}
					{#snippet note()}
						{#if stateSub(d)}<p>{stateSub(d)}</p>{/if}
						{#if !(retryAvailable(d) && isAdmin()) && d.retry_available_at && (d.code === 'acme_paused' || d.code === 'acme_paused_untried' || d.code === 'acme_rate_limited' || d.code === 'acme_identifier_paused')}<p>Try again now is available from {absoluteUTC(d.retry_available_at)}.</p>{/if}
					{/snippet}
					{#snippet action()}
						{#if retryAvailable(d) && isAdmin()}<button type="button" class="line-button" onclick={() => retry(d)} aria-disabled={ctx.busy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button>
						{:else if needsUpload(d) && isAdmin()}<a class="button line-button" href="{domainPath(ref, d.name)}/certificate">Upload certificate<span class="sr"> for {d.name}</span></a>{/if}
					{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(d: Domain, key: string)}
				{#if key === 'domain'}
					<code>{#each breakable(nameOf(d)) as part, i (i)}{part}<wbr />{/each}</code>
					{#if d.unicode}<span class="small">ASCII: <code>{d.name}</code></span>{/if}
					{#if d.primary}<span class="small">Primary domain</span>{/if}
					{#if d.redirect_to}<span class="small">Sends visitors to {d.redirect_to}</span>{/if}
				{:else if key === 'https'}
					<DomainState domain={d} badge />
					{#if stateSub(d)}<span class="small">{stateSub(d)}</span>{/if}
					{#if retryAvailable(d) && isAdmin()}
						<span class="acts top"><button type="button" onclick={() => retry(d)} aria-disabled={ctx.busy ? 'true' : undefined}>Try again now<span class="sr"> for {d.name}</span></button></span>
					{:else if d.retry_available_at && (d.code === 'acme_paused' || d.code === 'acme_paused_untried' || d.code === 'acme_rate_limited' || d.code === 'acme_identifier_paused')}
						<span class="small">Try again now is available from {absoluteUTC(d.retry_available_at)}.</span>
					{/if}
					{#if needsUpload(d) && isAdmin()}
						<span class="acts top"><a class="button" href="{domainPath(ref, d.name)}/certificate">Upload certificate<span class="sr"> for {d.name}</span></a></span>
					{/if}
				{:else if key === 'cert'}
					{const c = $derived(certificateText(d))}
					{c.main}{#if c.sub}<span class="small">{c.sub}</span>{/if}
				{:else if key === 'dns'}
					{#if d.dns}
						{const dh = $derived(splitHeading(d.dns.message.heading, d.dns.message.code))}
						<span><Mark symbol={dh.symbol} icon={dh.icon} />&nbsp;{dh.word}</span>
					{:else}
						<span><span aria-hidden="true">○</span>&nbsp;Not checked</span>
					{/if}
				{:else if key === 'details'}
					<a href={domainPath(ref, d.name)}>Details<span class="sr"> for {d.name}</span></a>
				{/if}
			{/snippet}
		</ResponsiveTable>
	{/if}
</Card>

<!-- An app without a port has no site, so there is nothing to protect or redirect. -->
{#if svc?.container_port || svc?.static || ((svc?.git || builtHere(svc?.image_ref)) && svc?.active_deploy)}{#key ctx.ref}<SiteRules {ctx} bind:this={rules} />{/key}{/if}
