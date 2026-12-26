<script lang="ts">
	// Settings > Certificates, the internal CA (plan 0046 G): make it, install its root on devices,
	// confirm a server, replace it and remove an old root. The panel cannot
	// see any device, so nothing here says "trusted". The key never leaves the panel and no answer
	// holds it.
	import { onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from './api';
	import { stepCtx } from './certs';
	import { DEVICES_ONLY, REVOKE_BEFORE, REVOKE_BOLD, TRUST_WARNING, fingerprintPairs, headerBytes, longDate, longDateTime, parseZones, rootFile, validUntil, type CA, type CAConfirmed, type CAs } from './internalca';
	import { loadErrorMessage, mutationMessage, notDone } from './services';

	type Props = {
		signedOut: (e: ApiError) => void;
		/** True while the CA or a server waits to be confirmed: the page says so at its top. */
		waiting?: boolean;
	};
	let { signedOut, waiting = $bindable(false) }: Props = $props();

	let data: CAs | undefined = $state();
	let loadError = $state('');
	let busy = $state(false);
	let confirm: ConfirmDialog | undefined = $state();

	const active = $derived(data?.cas.find((c) => c.state === 'active'));
	const old = $derived(data?.cas.filter((c) => c.state !== 'active') ?? []);
	const STATE: Record<string, string> = { active: 'In use', retired: 'Replaced. Its root is still to be removed from the devices.', lost: 'Its key cannot be opened any more. It signs nothing.' };

	$effect(() => {
		waiting = !!active?.unconfirmed || !!data?.unconfirmed_servers?.length;
	});

	// What an action came to is said under the section's heading, and takes focus there: the button
	// that asked may be gone, and the page's own regions are far above it.
	let regions: Alerts | undefined = $state();
	let said = $state('');
	let problem: string | null = $state(null);
	async function say(text: string) {
		problem = null;
		said = text;
		await tick();
		regions?.focusStatus();
	}
	async function fail(text: string) {
		said = '';
		problem = text;
		await tick();
		regions?.focus();
	}

	async function load() {
		try {
			data = await runAction<CAs>('internal_ca.get');
			loadError = '';
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => void load());

	function download(ca: CA) {
		const url = URL.createObjectURL(new Blob([ca.root_pem], { type: 'application/x-x509-ca-cert' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = rootFile(ca.name);
		a.click();
		URL.revokeObjectURL(url);
	}

	// ---- make and replace ----
	let form: Dialog | undefined = $state();
	let formAlerts: Alerts | undefined = $state();
	/** The authority being replaced; unset while the first one is made. */
	let replacing: CA | undefined = $state();
	let name = $state('');
	let zones = $state('');
	let typed = $state('');
	let nameError = $state('');
	let zonesError = $state('');
	let typedError = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');

	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		summary = msg;
		links = l;
		await tick();
		formAlerts?.focus();
		removeAlerts?.focus();
	}
	function clear() {
		summary = null;
		links = [];
		status = '';
		nameError = zonesError = typedError = '';
	}
	function openForm(of?: CA) {
		replacing = of;
		name = '';
		zones = of?.zones.join('\n') ?? '';
		typed = '';
		clear();
		form?.open();
	}

	async function make(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		clear();
		const list = parseZones(zones);
		const of = replacing;
		const probs: { id: string; text: string }[] = [];
		if (!name.trim()) {
			nameError = 'Give the CA a name. Devices show it.';
			probs.push({ id: 'ica-name', text: `Name: ${nameError}` });
		}
		if (list.length === 0 || list.length > 10) {
			zonesError = 'Enter one to ten zones, such as corp.internal.';
			probs.push({ id: 'ica-zones', text: `Zones: ${zonesError}` });
		}
		if (of && typed.trim() !== of.name) {
			typedError = `Type ${of.name} to replace it.`;
			probs.push({ id: 'ica-typed', text: typedError });
		}
		if (probs.length) return stop(`${of ? 'Not replaced' : 'No CA was made'}. Fix what is marked.`, probs);
		busy = true;
		status = 'Making the CA…';
		stepCtx.why = of ? `to replace the internal CA ${of.name}` : `to make the internal CA ${name.trim()}`;
		stepCtx.verb = of ? 'Replace the CA' : 'Make the CA';
		try {
			const out = await withStepUp(() => runAction<CA>(of ? 'internal_ca.replace' : 'internal_ca.create', { name: name.trim(), zones: list }));
			form?.close();
			await load();
			await say(of ? `${out.name} was made and signs from now on. Install its root on the devices, then switch the names and remove the old root.` : `${out.name} was made. Install its root on the devices that use these names.`);
		} catch (err) {
			if (err instanceof Cancelled) return void (status = 'Cancelled. Nothing was changed.');
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return signedOut(err);
			await stop(notDone(of ? 'Not replaced: ' : 'No CA was made: ', err));
		} finally {
			busy = false;
		}
	}

	// ---- remove ----
	let removal: Dialog | undefined = $state();
	let removeAlerts: Alerts | undefined = $state();
	let removing: CA | undefined = $state();
	let everywhere = $state(false);

	function openRemove(ca: CA) {
		removing = ca;
		everywhere = false;
		typed = '';
		clear();
		removal?.open();
	}

	async function remove(e: SubmitEvent) {
		e.preventDefault();
		const ca = removing;
		if (busy || !ca) return;
		clear();
		const probs: { id: string; text: string }[] = [];
		if (!everywhere) probs.push({ id: 'ica-removed', text: 'Remove the root from every device, then tick “Removed everywhere”.' });
		if (typed.trim() !== ca.name) {
			typedError = `Type ${ca.name} to remove it.`;
			probs.push({ id: 'ica-typed', text: typedError });
		}
		if (probs.length) return stop('Not removed.', probs);
		busy = true;
		status = `Removing ${ca.name}…`;
		stepCtx.why = `to remove the root of ${ca.name}`;
		stepCtx.verb = 'Remove the root';
		try {
			data = await withStepUp(() => runAction<CAs>('internal_ca.remove', { name: ca.name, fingerprint: ca.fingerprint, removed_everywhere: true }, undefined, headerBytes(ca.name)));
			removal?.close();
			await say(`The root of ${ca.name} was removed from the list.`);
		} catch (err) {
			if (err instanceof Cancelled) return void (status = 'Cancelled. Nothing was changed.');
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return signedOut(err);
			await stop(notDone('Not removed: ', err));
		} finally {
			busy = false;
		}
	}

	// ---- switch the names of an old authority to the new one ----
	async function switchNames(from: CA, to: CA) {
		if (busy) return;
		const names = from.names ?? [];
		const ok = await confirm?.ask({
			title: `Switch ${names.length === 1 ? names[0] : `${names.length} names`} to ${to.name}?`,
			lines: [names.join(', '), 'For each name its server makes a new key and ServerDock signs a certificate. A device without the new root is warned from then on.'],
			confirm: 'Switch'
		});
		if (!ok) return;
		busy = true;
		stepCtx.why = `to sign with ${to.name}`;
		stepCtx.verb = 'Switch';
		const failed: string[] = [];
		let done = 0;
		let cancelled = false;
		try {
			for (const n of names) {
				await say(`Switching ${n}…`);
				try {
					await withStepUp(() => runAction('domains.use_internal_ca', { name: n, fingerprint: to.fingerprint }));
					done++;
				} catch (err) {
					if (err instanceof Cancelled) {
						cancelled = true;
						break;
					}
					if (!(err instanceof ApiError)) throw err;
					if (err.status === 401) return signedOut(err);
					failed.push(`${n}: ${mutationMessage(err)}`);
				}
			}
			await load();
			const sum = `Switched ${done} of ${names.length}.`;
			if (failed.length) await fail(`${sum} Not switched: ${failed.join(' ')}`);
			else await say(cancelled ? `Cancelled. ${sum}` : sum);
		} finally {
			busy = false;
		}
	}

	// ---- the confirmations: a server, and the CA after a restore ----
	type Held = NonNullable<CAs['unconfirmed_servers']>[number];

	/** Asks, confirms and says what was signed at once. */
	async function confirmFor(what: string, ask: { title: string; lines: string[]; confirm: string }, why: string, run: () => Promise<CAConfirmed>) {
		if (busy) return;
		if (!(await confirm?.ask(ask))) return;
		busy = true;
		stepCtx.why = why;
		stepCtx.verb = 'Confirm';
		try {
			await say(`Confirming ${what}…`);
			const out = await withStepUp(run);
			await load();
			const signed = out.signed.length ? ` Signed now: ${out.signed.join(', ')}.` : '';
			if (out.failed?.length) await fail(`Confirmed: ${what}.${signed} Not signed: ${out.failed.join(', ')}. ${out.note}`);
			else await say(`Confirmed: ${what}.${signed} ${out.note}`);
		} catch (err) {
			if (err instanceof Cancelled) return void (await say('Cancelled. Nothing was changed.'));
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return signedOut(err);
			await load();
			await fail(notDone('Not confirmed: ', err));
		} finally {
			busy = false;
		}
	}

	const enrolled = (h: Held) => `It was enrolled on ${longDateTime(h.enrolled_at)}${h.enrolled_from ? ` from ${h.enrolled_from}` : ', from an address that was not recorded'}.`;

	const confirmServer = (h: Held) =>
		confirmFor(
			h.server,
			{
				title: `Confirm ${h.server} for the internal CA?`,
				lines: [enrolled(h), `Confirm only if the machine that enrolled as ${h.server} is yours: it gets certificates that your devices accept.`, 'Its certificates are renewed again, and those that are due or missing are signed now.'],
				confirm: `Confirm ${h.server}`
			},
			`to confirm ${h.server} for the internal CA`,
			() => runAction<CAConfirmed>('internal_ca.confirm_server', { server: h.server, enrolled_at: h.enrolled_at })
		);

	const confirmCA = (ca: CA) =>
		confirmFor(
			ca.name,
			{
				title: `Is ${ca.name} still the CA your devices trust?`,
				lines: [`SHA-256 of its root: ${fingerprintPairs(ca.fingerprint)}`, 'Compare it with the root installed on a device. If it differs, cancel and replace the CA.'],
				confirm: `Confirm ${ca.name}`
			},
			`to confirm the internal CA ${ca.name}`,
			() => runAction<CAConfirmed>('internal_ca.confirm', { name: ca.name, fingerprint: ca.fingerprint })
		);
</script>

<ConfirmDialog bind:this={confirm} />

<section aria-labelledby="ica-title" data-testid="internal-ca" class="ica">
	<h2 id="ica-title" tabindex="-1">Internal CA</h2>
	<Alerts error={problem} status={said} bind:this={regions} />
	<p>For names no public authority can certify, such as wiki.corp.internal. <a href="https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/internal-ca.md">Read the guide</a></p>
	<p>{DEVICES_ONLY}</p>

	{#if loadError}
		<p>The internal CA could not be read: {loadError}</p>
		<p><button type="button" onclick={load}>Try again<span class="sr"> to read the internal CA</span></button></p>
	{:else if data}
		{#if active?.unconfirmed}
			<div class="held" data-testid="restored">
				<p><strong>ServerDock was restored from a backup. Is {active.name} still the CA your devices trust?</strong> Nothing is signed until you confirm it. The backup may be from before the CA was replaced.</p>
				<p>Fingerprint (SHA-256) of its root: <span class="mono">{fingerprintPairs(active.fingerprint)}</span></p>
				<p><button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => confirmCA(active)}>Confirm {active.name}…</button></p>
				<p class="hint">If your devices trust another root, replace this CA with a new one and install its root{old.length ? ' (remove the old root from the list first)' : ''}.</p>
			</div>
		{/if}

		{#each data.unconfirmed_servers ?? [] as h (h.server)}
			<div class="held" data-testid="unconfirmed">
				<p><strong>Confirm {h.server}.</strong> Nothing is signed for it until you do.</p>
				<p>{enrolled(h)}</p>
				<p><button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => confirmServer(h)}>Confirm {h.server}…</button></p>
			</div>
		{/each}

		{#if !active}
			<p><button type="button" class="primary" onclick={() => openForm()}>Make an internal CA…</button></p>
		{/if}

		{#each data.cas as ca (ca.fingerprint)}
			<div class="panel card" role="group" aria-labelledby="ica-{ca.fingerprint.slice(0, 12)}" data-testid="ca-{ca.state}">
					<h3 id="ica-{ca.fingerprint.slice(0, 12)}">{ca.state === 'active' ? ca.name : `Old root: ${ca.name}`}</h3>
					<p><strong>{STATE[ca.state] ?? ca.state}</strong></p>
					<dl>
						<dt>Zones</dt>
						<dd>{ca.zones.join(', ')}</dd>
						<dt>Valid until</dt>
						<dd>{longDate(ca.not_after)}</dd>
						<dt>Fingerprint (SHA-256)</dt>
						<dd class="mono">{fingerprintPairs(ca.fingerprint)}</dd>
						<dt>Domains served with it</dt>
						<dd>{ca.names?.length ? ca.names.join(', ') : 'None'}</dd>
					</dl>
					{#if ca.state === 'active'}
						<p>{TRUST_WARNING}</p>
					{/if}
					<p>{REVOKE_BEFORE}<strong>{REVOKE_BOLD}</strong>. {validUntil(ca.not_after)}</p>

					{#if ca.state === 'active'}
						<p><button type="button" onclick={() => download(ca)}>Download the root certificate</button></p>
						<details>
							<summary>How to trust it on a device</summary>
							<p>Copy the file to the device. Compare the fingerprint the device shows with the one above before you accept it.</p>
							<ul>
								<li><strong>Windows:</strong> open the file, Install Certificate, Local Machine, then place it in “Trusted Root Certification Authorities”.</li>
								<li><strong>macOS:</strong> add it to the System keychain in Keychain Access, open it, and under Trust choose “Always Trust”.</li>
								<li><strong>iPhone and iPad:</strong> open the file, install the profile in Settings, then switch it on under General, About, Certificate Trust Settings.</li>
								<li><strong>Android:</strong> in Settings, search for “CA certificate” and install it from the file. Browsers accept it; many apps do not.</li>
								<li><strong>Linux:</strong> on Debian and Ubuntu copy it to /usr/local/share/ca-certificates and run update-ca-certificates. Also import it in the browser.</li>
								<li><strong>Firefox:</strong> Settings, Privacy &amp; Security, View Certificates, Authorities, Import, and trust it for websites.</li>
							</ul>
						</details>
						<p class="btns">
							{#if old.length === 0}<button type="button" onclick={() => openForm(ca)}>Replace this CA…</button>{/if}
							<button type="button" onclick={() => openRemove(ca)}>Remove this CA…</button>
						</p>
						{#if old.length > 0}<p class="hint">It can be replaced again after the old root is removed.</p>{/if}
					{:else}
						<ol>
							{#if active}
								<li>Install the root of {active.name} on every device.</li>
								<li>
									{#if ca.names?.length}
										Switch the names to {active.name}.
										<p><button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => switchNames(ca, active)}>Switch the names to {active.name}…</button></p>
									{:else}
										The names are switched: none is served with this one.
									{/if}
								</li>
							{:else}
								<li>Make a new internal CA, install its root on every device, and switch the names to it.</li>
							{/if}
							<li>
								Remove the old root from every device, then from this list.
								<p><button type="button" onclick={() => openRemove(ca)}>Remove the old root…</button></p>
							</li>
						</ol>
						<p><button type="button" onclick={() => download(ca)}>Download the old root certificate</button></p>
					{/if}
			</div>
		{/each}
	{/if}
</section>

<Dialog bind:this={form} title={replacing ? `Replace ${replacing.name}` : 'Make an internal CA'} onclose={clear} headingFirst={!!replacing} wide dismissable={!busy}>
	<form novalidate onsubmit={make} aria-busy={busy} data-hold={busy}>
		{#if replacing}
			<p>A new CA is made beside {replacing.name}, which then signs no more. Its certificates work until they end. Afterwards: install the new root, switch the names, remove the old root.</p>
			<p>The old root’s fingerprint: <span class="mono">{fingerprintPairs(replacing.fingerprint)}</span></p>
		{/if}
		<p>{TRUST_WARNING}</p>
		<Alerts error={summary} {links} {status} bind:this={formAlerts} />
		<Field id="ica-name" label={replacing ? 'Name of the new CA' : 'Name'} bind:value={name} autocomplete="off" maxlength={57} error={nameError} hint="Devices show it, for example Home network." />
		<div class="field">
			<label for="ica-zones">Zones</label>
			<textarea id="ica-zones" rows="3" bind:value={zones} autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid={zonesError ? 'true' : undefined} aria-describedby={zonesError ? 'ica-zones-hint ica-zones-error' : 'ica-zones-hint'}></textarea>
			<p class="hint" id="ica-zones-hint">One per line, such as corp.internal. Only names inside them can be signed. A bare ending such as lan covers every such name on any network your devices join, so one of your own, such as corp.internal, is safer. Wildcards are not supported.</p>
			{#if zonesError}<p class="error" id="ica-zones-error">{zonesError}</p>{/if}
		</div>
		{#if replacing}
			<Field id="ica-typed" label="Type {replacing.name} to confirm" bind:value={typed} autocomplete="off" error={typedError} />
		{/if}
		<div class="actions">
			<button type="button" onclick={() => !busy && form?.close()}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{replacing ? 'Replace the CA' : 'Make the CA'}</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={removal} title={removing?.state === 'active' ? `Remove the internal CA ${removing.name}?` : `Remove the old root of ${removing?.name ?? ''}?`} onclose={clear} headingFirst dismissable={!busy}>
	{#if removing}
		<form novalidate onsubmit={remove} aria-busy={busy} data-hold={busy}>
			<p>Its fingerprint: <span class="mono">{fingerprintPairs(removing.fingerprint)}</span></p>
			<p>Remove this root from every device that has it. ServerDock cannot do that, or see whether you did.</p>
			{#if removing.names?.length}
				<p data-testid="still-used"><strong>Domains are still served with it: {removing.names.join(', ')}.</strong> It cannot be removed until they use another certificate.</p>
			{/if}
			<Alerts error={summary} {links} {status} bind:this={removeAlerts} />
			<label class="chk"><input type="checkbox" id="ica-removed" bind:checked={everywhere} /><span>Removed everywhere</span></label>
			<Field id="ica-typed" label="Type {removing.name} to confirm" bind:value={typed} autocomplete="off" error={typedError} />
			<div class="actions">
				<button type="button" onclick={() => !busy && removal?.close()}>Cancel</button>
				<button type="submit" class="danger-confirm" aria-disabled={busy || !everywhere || typed.trim() !== removing.name ? 'true' : undefined}>Remove the root</button>
			</div>
		</form>
	{/if}
</Dialog>

<style>
	.ica {
		margin-top: 2rem;
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
	.held {
		margin: 0 0 1rem;
		padding: 0 0.875rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.card {
		margin: 0 0 1rem;
		padding: 1rem min(1.25rem, 6.25vw);
	}
	h3 {
		margin: 0;
		font-size: 1rem;
	}
	dt {
		font-weight: 600;
	}
	dd {
		margin: 0 0 0.5rem;
	}
	.mono {
		font-family: var(--mono);
		font-size: 0.8125rem;
	}
	summary {
		min-height: var(--target);
		display: list-item;
		line-height: var(--target);
	}
	.btns {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	textarea {
		display: block;
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
</style>
