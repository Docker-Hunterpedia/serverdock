<script lang="ts">
	// Add domain (plan 0006 step 12, UI item 1): the name, how its certificate comes, an optional
	// Check DNS, then a confirmation that names the domain, the service and what happens next.
	// One status region: the Check DNS result is said there once, and focus stays on the button.
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import DnsResult from '../../../../../../../lib/DnsResult.svelte';
	import Field from '../../../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../../../../lib/api';
	import { checkDomain, checkFailure, dnsAnnouncement, domainPath, domainsPath, listDomains, recordsHint, rememberAddrs, splitHeading, type DnsCheck, type Domain, type DomainChange } from '../../../../../../../lib/domains';
	import { domainNotice } from '../../../../../../../lib/domainflow.svelte';
	import { mutationMessage, servicePath } from '../../../../../../../lib/services';

	const project = $derived(page.params.project ?? '');
	const svcName = $derived(page.params.name ?? '');
	const ref = $derived(`${project}/${svcName}`);

	let name = $state('');
	let source: 'automatic' | 'upload' = $state('automatic');
	let test = $state(false);
	let nameError = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let result: DnsCheck | undefined = $state();
	let checking = $state(false);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let others: Domain[] = [];
	let ctrl: AbortController | undefined;

	onMount(() => {
		ctrl = new AbortController();
		// Only for the confirmation's note about another failing domain; the page works without it.
		listDomains(undefined, ctrl.signal).then(
			(l) => (others = l.domains),
			() => {}
		);
	});
	onDestroy(() => ctrl?.abort());
	beforeNavigate(() => confirm?.close());

	const typed = $derived(name.trim().toLowerCase());
	const hint = $derived(`For example shop.example.com. At your DNS provider, point it at this server: ${recordsHint()}.`);

	async function fail(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		summary = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	async function checkDns() {
		if (checking) return;
		if (!typed) {
			nameError = 'Enter a domain name such as shop.example.com.';
			await fail('Enter a domain name first, then check its DNS.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			return;
		}
		nameError = '';
		summary = null;
		links = [];
		checking = true;
		result = undefined;
		status = `Checking DNS for ${typed}…`;
		try {
			const r = await checkDomain(typed);
			rememberAddrs(r);
			result = r;
			status = '';
			await tick();
			status = dnsAnnouncement(r);
		} catch (e) {
			status = '';
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			await fail(checkFailure(e));
		} finally {
			checking = false;
		}
	}

	/** The notes the confirmation adds when they apply: DNS not ready, and another name still failing. */
	function notes(): string[] {
		const out: string[] = [];
		if (source === 'automatic' && result && result.name === typed && result.message.heading.startsWith('▲')) {
			out.push(`DNS isn't ready: ${splitHeading(result.message.heading).word}. ${result.message.happened.trim()} The certificate request will fail until it does; ServerDock keeps retrying automatically.`);
		}
		const failing = others.find((d) => d.source === 'automatic' && (d.state === 'needs_action' || d.state === 'paused') && d.code !== 'proxy_config_failed');
		if (failing) {
			out.push(`${failing.name} is still failing to get a certificate. Adding a domain reloads the proxy, and a reload retries every name that has no certificate yet. Let's Encrypt limits failed attempts, so ServerDock pauses a name that keeps failing.`);
		}
		return out;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		status = '';
		if (!typed) {
			nameError = 'Enter a domain name such as shop.example.com.';
			await fail('The domain was not added. Fix the problem and add it again.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			return;
		}
		nameError = '';
		summary = null;
		links = [];
		const upload = source === 'upload';
		const ok = await confirm?.ask({
			title: `Add ${typed} to ${svcName}?`,
			lines: upload
				? [
						`ServerDock will add ${typed} to the service ${svcName} and wait for a certificate you upload. Until you upload one, visitors see a certificate warning, or Cloudflare error 526.`,
						'You upload the certificate and key on the next screen.'
					]
				: [
						`ServerDock will add ${typed} to the service ${svcName} and start getting a free certificate from Let's Encrypt for it.${test ? ' It uses the test service, so browsers will warn.' : ` Visitors who open ${typed} will reach ${svcName}.`}`,
						'This takes a few minutes. The proxy loads the new configuration once; your other apps keep serving.'
					],
			warnings: notes(),
			confirm: `Add ${typed}`
		});
		if (!ok) return;
		busy = true;
		status = `Adding ${typed}…`;
		try {
			const out = await runAction<DomainChange>('domains.add', { service: ref, name: typed, source, ...(source === 'automatic' && test ? { test_certs: true } : {}) });
			const added = out.domain.name;
			status = '';
			if (upload) {
				domainNotice.message = out.applied ? `${added} was added. Upload its certificate and key now.` : `${added} was added. ${out.notice ?? ''} Upload its certificate and key now.`.replace(/\s+/g, ' ');
				await goto(`${domainPath(ref, added)}/certificate`);
			} else {
				domainNotice.message = out.applied ? `${added} was added. ServerDock is getting a certificate; it shows Setting up HTTPS until Let's Encrypt answers.` : `${added} was added. ${out.notice ?? ''}`.trim();
				await goto(domainsPath(ref));
			}
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(err.code)}`));
			if (err.status === 400 || err.status === 409) {
				// The server's words go to the field once; the summary says where to look.
				nameError = err.message.replace(/^[a-z_.]+:\s*/i, '');
				await fail('The domain was not added.', [{ id: 'f-name', text: `Domain name: ${nameError}` }]);
			} else await fail(`The domain was not added: ${mutationMessage(err)}`);
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Add domain · {svcName} · {project} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={confirm} />

<PageHeading>Add domain</PageHeading>
<p class="note"><a href="/services">Services</a> / {project} / <a href={servicePath({ project, name: svcName })}>{svcName}</a> / <a href={domainsPath(ref)}>Domains</a> / Add domain</p>

<Alerts error={summary} {links} {status} bind:this={alerts} />

<form novalidate onsubmit={submit} class="form" aria-busy={busy}>
	<h2>Add domain to {svcName}</h2>
	<Field id="f-name" label="Domain name" bind:value={name} autocomplete="off" error={nameError} {hint} />

	<fieldset aria-describedby="cert-hint">
		<legend>Certificate</legend>
		<p class="hint" id="cert-hint">How this domain gets its HTTPS certificate. You can change it later.</p>
		<div class="choices">
			<div class="choice">
				<input type="radio" name="source" id="src-auto" value="automatic" bind:group={source} aria-describedby="src-auto-h" />
				<label for="src-auto">Automatic (Let's Encrypt), recommended</label>
				<p class="hint" id="src-auto-h">Free. ServerDock gets the certificate and renews it. Needs ports 80 and 443 open to the internet.</p>
			</div>
			<div class="choice">
				<input type="radio" name="source" id="src-up" value="upload" bind:group={source} aria-describedby="src-up-h" />
				<label for="src-up">I'll upload my own (for example a Cloudflare Origin certificate)</label>
				<p class="hint" id="src-up-h">You add the domain now and upload the certificate and key on the next screen. Until then visitors see a certificate warning.</p>
			</div>
		</div>
	</fieldset>

	{#if source === 'automatic'}
		<div class="field">
			<label class="chk"><input type="checkbox" id="f-test" bind:checked={test} aria-describedby="test-h" /> Use test certificates while I set this up (browsers will warn)</label>
			<p class="hint indent" id="test-h">Let's Encrypt's staging service has much higher limits, so you can try things safely. Switch to real certificates when you are done.</p>
		</div>
	{/if}

	<div class="actions dns-actions">
		<button type="button" id="check-dns" onclick={checkDns} aria-disabled={checking ? 'true' : undefined} aria-describedby="check-dns-h dns-result">Check DNS</button>
		<span class="hint nomargin" id="check-dns-h">Optional. Looks up the name and tests whether it reaches this server.</span>
	</div>
	<div id="dns-result" class="result">{#if result}<DnsResult {result} />{/if}</div>

	<div class="actions">
		<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Adding the domain…' : 'Add domain'}</button>
		<a class="button" href={domainsPath(ref)}>Cancel</a>
	</div>
</form>

<style>
	.form {
		max-width: 40rem;
	}
	h2 {
		font-size: 1.125rem;
	}
	fieldset {
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		margin: 0 0 1rem;
		padding: 0.75rem 1rem;
		min-width: 0;
	}
	legend {
		font-weight: 600;
		padding: 0 0.25rem;
	}
	.choices {
		display: grid;
		gap: 0.25rem;
	}
	.choice {
		padding: 0.25rem 0;
	}
	.choice input,
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0 0.5rem 0 0;
		vertical-align: middle;
	}
	.choice label,
	.chk {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-weight: 600;
	}
	.choice .hint,
	.indent {
		margin: 0 0 0 1.75rem;
	}
	.dns-actions {
		margin-top: 0;
		align-items: center;
	}
	.nomargin {
		margin: 0;
	}
	.result {
		margin-top: 0.75rem;
	}
</style>
