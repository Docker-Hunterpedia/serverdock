<script lang="ts">
	// Settings > HTTPS (plan 0006 step 13, UI item 5): the contact email, the authority in use
	// (read only), this server's addresses and the no-roots warning. One status region, one alert.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import DnsResult from '../../../../lib/DnsResult.svelte';
	import DomainMessage from '../../../../lib/DomainMessage.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import SettingsNav from '../../../../lib/SettingsNav.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import { checkDomain, checkFailure, dnsAnnouncement, getAcme, listDomains, rememberAddrs, serverAddrs, type AcmeInfo, type AcmeSet, type DnsCheck, type DomainList } from '../../../../lib/domains';
	import { mutationMessage } from '../../../../lib/services';

	let info: AcmeInfo | undefined = $state();
	let list: DomainList | undefined = $state();
	let email = $state('');
	let emailError = $state('');
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;
	let addrs = $state([...serverAddrs.list]);
	let lookup = $state('');
	let looked: DnsCheck | undefined = $state();
	let looking = $state(false);

	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function handle(e: unknown, prefix = '') {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await stop(prefix + mutationMessage(e));
	}

	async function loadAll() {
		ctrl?.abort();
		ctrl = new AbortController();
		error = null;
		try {
			const [a, l] = await Promise.all([getAcme(ctrl.signal), listDomains(undefined, ctrl.signal)]);
			info = a;
			list = l;
			email = a.email ?? '';
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			await handle(e, 'Could not load the HTTPS settings. ');
		}
	}
	onMount(() => void loadAll());
	onDestroy(() => ctrl?.abort());

	const contactProblem = $derived(list?.domains.find((d) => d.code === 'acme_contact_default')?.message);
	let lookupError = $state('');
	const authority = $derived(info?.ca === 'custom' ? 'Custom' : info?.ca === 'internal' ? 'Internal test authority' : "Let's Encrypt (production)");

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const v = email.trim();
		emailError = '';
		error = null;
		links = [];
		if (v && (!/^[^\s@{}]+@[^\s@{}]+\.[^\s@{}]+$/.test(v) || v.length > 254)) {
			emailError = 'Enter one email address, such as ops@example.com.';
			return stop('The email was not saved. Fix the problem and save again.', [{ id: 'f-email', text: `Contact email: ${emailError}` }]);
		}
		busy = true;
		status = 'Saving the contact email…';
		try {
			const out = await runAction<AcmeSet>('acme.set', v ? { email: v } : {});
			info = { ...(info as AcmeInfo), email_set: out.email_set, email: v };
			status = '';
			await tick();
			status = out.email_set ? (out.applied ? 'Contact email saved.' : `Contact email saved. ${out.notice ?? ''}`.trim()) : 'Contact email cleared.';
		} catch (err) {
			if (err instanceof ApiError && (err.status === 400 || err.status === 409)) {
				emailError = err.message;
				await stop('The email was not saved. Fix the problem and save again.', [{ id: 'f-email', text: `Contact email: ${err.message}` }]);
			} else await handle(err, 'The email was not saved: ');
		} finally {
			busy = false;
		}
	}

	async function findAddresses(e: SubmitEvent) {
		e.preventDefault();
		const n = lookup.trim().toLowerCase();
		if (looking) return;
		lookupError = '';
		if (!n) {
			lookupError = 'Enter a domain name such as shop.example.com.';
			return void (await stop('Enter a domain name first, then check its DNS.', [{ id: 'f-lookup', text: `Domain name to check: ${lookupError}` }]));
		}
		looking = true;
		status = `Checking DNS for ${n}…`;
		try {
			const r = await checkDomain(n);
			rememberAddrs(r);
			addrs = [...serverAddrs.list];
			looked = r;
			status = '';
			await tick();
			status = dnsAnnouncement(r);
		} catch (err) {
			status = '';
			if (err instanceof ApiError && err.status !== 401) await stop(checkFailure(err));
			else await handle(err);
		} finally {
			looking = false;
		}
	}
</script>

<svelte:head>
	<title>HTTPS · ServerDock</title>
</svelte:head>

<SettingsNav current="https" />
<PageHeading>HTTPS</PageHeading>

<Alerts {error} {links} {status} bind:this={alerts} />

{#if !info}
	{#if !error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={loadAll}>Try again</button></div>{/if}
{:else}
	{#if list?.no_roots}
		<section aria-labelledby="nr-h" class="block">
			<h2 id="nr-h">Certificate trust</h2>
			<DomainMessage message={{ code: 'no_roots', heading: "◌ Can't check trust", happened: "This server has no system CA certificates, so ServerDock can't confirm certificates are trusted.", todo: "Install your system's CA certificates package (for example ca-certificates)." }} />
		</section>
	{/if}

	<section aria-labelledby="email-h" class="block">
		<h2 id="email-h">Contact email</h2>
		{#if contactProblem}<DomainMessage message={contactProblem} />{/if}
		<form novalidate onsubmit={save} aria-busy={busy}>
			<Field
				id="f-email"
				label="Contact email (optional)"
				type="email"
				bind:value={email}
				autocomplete="email"
				error={emailError}
				hint="Let's Encrypt no longer sends expiry emails. The address is only used if Let's Encrypt needs to reach you about your account. Clearing it doesn't remove it from the existing Let's Encrypt account; ServerDock keeps using that account."
			/>
			<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save contact email</button></div>
		</form>
	</section>

	<section aria-labelledby="ca-h" class="block">
		<h2 id="ca-h">Certificate authority in use</h2>
		<dl class="kv">
			<dt>Authority</dt><dd>{authority}</dd>
			{#if info.ca !== 'letsencrypt'}<dt>Set by</dt><dd>{info.ca === 'custom' ? 'The server flag --acme-directory. It can’t be changed here.' : 'The server flag --tls-issuer. It can’t be changed here.'}</dd>{/if}
		</dl>
		{#if info.ca === 'letsencrypt'}
			<p class="hint">Read only. Test certificates, when you turn them on for a domain, use Let's Encrypt's staging service.</p>
		{:else}
			<p class="hint">With a custom authority, every retry reaches it. ServerDock pauses a name that keeps failing.</p>
		{/if}
	</section>

	<section aria-labelledby="ad-h" class="block">
		<h2 id="ad-h">This server's addresses</h2>
		{#if addrs.length}
			<ul class="addrs">{#each addrs as a (a)}<li><code>{a}</code></li>{/each}</ul>
			<p class="hint">At your DNS provider, point a domain at this server with an A record to the IPv4 address and, if you use IPv6, an AAAA record to the IPv6 address. A wrong AAAA record makes certificates fail.</p>
		{:else if looked}
			<p>None found on this server.</p>
		{:else}
			<p class="hint">ServerDock learns its public addresses when it checks a domain. Enter a domain name to look them up; nothing is changed.</p>
		{/if}
		<form novalidate onsubmit={findAddresses} class="lookup">
			<Field id="f-lookup" label="Domain name to check" bind:value={lookup} autocomplete="off" error={lookupError} hint="For example shop.example.com." />
			<div class="actions"><button type="submit" aria-disabled={looking ? 'true' : undefined}>Check DNS</button></div>
		</form>
		{#if looked}<DnsResult result={looked} />{/if}
	</section>
{/if}

<style>
	.block {
		margin: 0 0 1.5rem;
		max-width: 44rem;
	}
	.kv {
		display: grid;
		grid-template-columns: minmax(7rem, 11rem) 1fr;
		gap: 0.25rem 1rem;
		margin: 0 0 0.5rem;
	}
	.kv dt {
		font-weight: 600;
	}
	.kv dd {
		margin: 0;
	}
	.addrs {
		list-style: none;
		padding: 0;
		margin: 0 0 0.5rem;
	}
</style>
