<script lang="ts">
	// Add or change one backup target (plan 0042, A). SFTP is read first (the host key, before any sign-in), its fingerprint is
	// compared by a person, and only then anything is saved. Secrets leave the fields after every attempt.
	import { onMount, tick } from 'svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, unknownOutcome, withStepUp } from './api';
	import Field from './Field.svelte';
	import { focusStatus } from './focus';
	import type { MaintView } from './maintview.svelte';
	import { notDone } from './services';
	import { KINDS, LABELS, LOCAL_SENTENCE, check, draftOf, sameSftp, toInput, type Errors, type Kind, type Probe, type Target, type Targets } from './targets';

	type Props = { view: MaintView; edit?: Target; list: Targets; onsaved: () => Promise<boolean>; onclose: () => void };
	let { view, edit, list, onsaved, onclose }: Props = $props();

	const start = () => draftOf(edit);
	let d = $state(start());
	let errors: Errors = $state({});
	let probe: (Probe & { asked: string }) | undefined = $state();
	let confirmed = $state(false);
	let confirmError = $state('');
	let busy = $state(false);
	let heading: HTMLElement | undefined = $state();
	let found: HTMLElement | undefined = $state();
	onMount(() => heading?.focus());

	/** While copies are kept there, the place is fixed: only the credentials change. */
	const fixed = $derived(!!edit?.copies);
	const asked = $derived(`${d.host.trim()} ${d.port} ${d.allow_private}`);
	const key = $derived(probe && probe.asked === asked ? probe : undefined);
	const samekey = $derived(!!key && key.fingerprint === edit?.fingerprint);
	const keeps = $derived(
		!edit?.has_secret ? false : d.kind === 'sftp' ? sameSftp(edit, d, key?.fingerprint) : edit.endpoint === d.endpoint.trim().replace(/\/+$/, '') && edit.access_key === d.access_key.trim()
	);
	const newKey = $derived(d.kind === 'sftp' && d.auth === 'key' && !!edit && !!key && !keeps);

	const ids = (e: Errors) => Object.entries(e).map(([k, v]) => ({ id: `bt-${k}`, text: `${LABELS[k as keyof typeof LABELS]}: ${v}` }));
	const count = (n: number) => `${n} ${n === 1 ? 'problem' : 'problems'}.`;

	const CHANGED_KEY = 'The server may have been reinstalled, or someone may be answering in its place. Ask your provider before you trust it.';

	async function failed(e: unknown, prefix: string, check: string, after = '') {
		if (e instanceof Cancelled) return view.say(`Cancelled. Nothing was changed.${after}`);
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return view.fail(e, prefix);
		if (e.code === 'network') {
			await onsaved();
			return view.stop(`${prefix}${unknownOutcome(check)}${after}`);
		}
		await view.stop(`${notDone(prefix, e)}${after}`);
	}

	async function connect() {
		if (busy) return;
		const errs = check({ ...d, name: d.name || 'x', user: d.user || 'x', auth: 'key' }, false);
		errors = errs;
		if (Object.keys(errs).length) return view.stop(`${count(Object.keys(errs).length)} The server was not contacted.`, ids(errs));
		busy = true;
		probe = undefined;
		confirmed = false;
		confirmError = '';
		const q = asked;
		view.stepWhy = 'to connect to the SFTP server';
		view.stepVerb = 'Connect';
		view.say('Reading the server’s key…');
		try {
			const out = await withStepUp(() => runAction<Probe>('backups.target_probe_host', { host: d.host.trim(), port: Number(d.port), allow_private: d.allow_private }, giveUpAfter(30_000)));
			probe = { ...out, asked: q };
			await tick();
			found?.focus();
			// after the focus, so that it is not talked over
			view.say(
				out.fingerprint === edit?.fingerprint
					? 'The server answered with the key that is pinned.'
					: edit?.fingerprint
						? `This is not the pinned key. ${CHANGED_KEY}`
						: 'The server answered. Compare its fingerprint before you save.'
			);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') await view.stop('Could not reach the server. Try again.');
			else await failed(e, 'Not connected: ', 'try again');
		} finally {
			busy = false;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		if (d.kind === 'sftp' && !key) return view.stop('Connect first: the server’s key is read and shown before anything is saved.', [{ id: 'bt-connect', text: 'Connect' }]);
		const errs = check(d, keeps);
		errors = errs;
		confirmError = d.kind === 'sftp' && !samekey && !confirmed ? 'Compare the fingerprint, then tick this.' : '';
		const links = [...ids(errs), ...(confirmError ? [{ id: 'bt-confirm', text: 'The fingerprint' }] : [])];
		if (links.length) return view.stop(`${count(links.length)} Nothing was saved.`, links);
		busy = true;
		view.stepWhy = 'to save the backup target';
		view.stepVerb = 'Save';
		view.say('Saving…');
		const input = toInput(d, edit?.id, keeps, key?.host_key ?? '');
		const cleared = input.secret_key ? ' The secret key field was cleared: type it again.' : input.password ? ' The password field was cleared: type it again.' : '';
		try {
			const out = await withStepUp(() => runAction<Target>('backups.target_set', input, giveUpAfter(60_000)));
			const line = out.kind === 'sftp' && out.auth === 'key' && (!keeps || !edit) ? ' Add its public key, shown below, to the server, then choose Test.' : ' Choose Test to check it.';
			const read = await onsaved();
			onclose();
			view.say(`Saved ${out.name}.${line}${read ? '' : ' The list could not be read again: use Refresh.'}`);
			await focusStatus();
		} catch (err) {
			await failed(err, 'Not saved: ', 'look at the list before saving again', cleared);
		} finally {
			d.secret_key = d.password = '';
			busy = false;
		}
	}
</script>

{#snippet tickbox(k: 'path_style' | 'allow_http' | 'allow_private', label: string, hint: string)}
	<label class="chk"><input type="checkbox" bind:checked={d[k]} aria-describedby="bt-{k}-h" /> {label}</label>
	<p id="bt-{k}-h" class="hint">{hint}</p>
{/snippet}
{#snippet text(k: 'name' | 'endpoint' | 'region' | 'bucket' | 'prefix' | 'access_key' | 'dir' | 'host' | 'port' | 'user' | 'folder', hint: string, place = false)}
	<Field id="bt-{k}" label={LABELS[k]!} bind:value={d[k]} error={errors[k]} readonly={place && fixed} {hint} autocomplete="off" inputmode={k === 'port' ? 'numeric' : undefined} />
{/snippet}

<h2 tabindex="-1" bind:this={heading}>{edit ? `Change ${edit.name}` : 'Add a target'}</h2>
<form onsubmit={save} novalidate aria-busy={busy} data-hold={busy}>
	{#if fixed}<p class="unknown-note">{edit?.copies === 1 ? '1 copy is' : `${edit?.copies} copies are`} kept here, so the place cannot be changed: only the credentials. A new place is a new target.</p>{/if}
	{#if !edit}
		<fieldset>
			<legend>Kind</legend>
			{#each Object.entries(KINDS) as [k, label] (k)}
				<label class="chk"><input type="radio" name="bt-kind" value={k} checked={d.kind === k} onchange={() => ((d.kind = k as Kind), (errors = {}), (probe = undefined))} /> {label}</label>
			{/each}
		</fieldset>
	{/if}
	{@render text('name', 'To tell the targets apart.')}
	{#if d.kind === 's3'}
		<p class="hint">An S3 target takes up to 160 GB per copy.</p>
		{@render text('endpoint', "The S3 service's address, for example https://s3.eu-central-1.amazonaws.com or your MinIO address.", true)}
		{@render text('region', '')}
		{@render text('bucket', '', true)}
		{@render text('prefix', 'Optional. Backups go under it, for example servers/web1/.', true)}
		{@render text('access_key', '')}
		<Field id="bt-secret_key" label="Secret key" type="password" bind:value={d.secret_key} error={errors.secret_key} autocomplete="new-password" hint={keeps ? 'A secret key is saved and never shown. Leave this empty to keep it, or type a new one.' : 'Sealed with the master key; never shown again.'} />
		{@render tickbox('path_style', 'Path-style addresses', 'On for MinIO and most services that are not AWS.')}
		{@render tickbox('allow_http', 'Allow plain http', 'Only for a local test service: the keys and backups would cross the network without TLS.')}
		{@render tickbox('allow_private', 'Allow private addresses', 'For a MinIO on your own network. Loopback and cloud metadata addresses are refused even then. The change is recorded in the audit log.')}
	{:else if d.kind === 'local'}
		<p class="unknown-note">{LOCAL_SENTENCE} Choose S3 or SFTP to keep copies somewhere else.</p>
		{@render text('dir', `Empty: ${list.default_dir ?? 'the default folder'}.${list.backup_roots?.length ? ` Or a folder inside ${list.backup_roots.join(' or ')}.` : ' Another disk needs ServerDock started with --backup-root.'}`, true)}
		<p class="hint">It needs room for one more copy than you keep: an old copy goes only after the new one is checked.</p>
	{:else}
		{@render text('host', 'A name or an IP address.', true)}
		{@render text('port', '', true)}
		{@render tickbox('allow_private', 'Allow private addresses', 'For a server on your own network. Loopback and cloud metadata addresses are refused even then.')}
		<div class="actions"><button type="button" id="bt-connect" onclick={connect} aria-disabled={busy ? 'true' : undefined}>Connect</button></div>
		<p class="hint">Reads the server's key and hangs up. Nothing is sent to sign in.</p>
		{#if key}
			<div class="long" data-testid="host-key">
				<h3 tabindex="-1" bind:this={found}>The server's key</h3>
				<p id="bt-fp"><code class="long">{key.fingerprint}</code> ({key.key_type})</p>
				{#if samekey}
					<p>It is the key that is pinned now.</p>
				{:else}
					{#if edit?.fingerprint}<p class="unknown-note">This is <strong>not</strong> the pinned key, {edit.fingerprint}. {CHANGED_KEY}</p>{/if}
					<p>Compare it with the fingerprint your provider publishes, or run <code>ssh-keygen -lf</code> on the server's host key file.</p>
					<label class="chk"><input id="bt-confirm" type="checkbox" bind:checked={confirmed} aria-invalid={confirmError && !confirmed ? 'true' : undefined} aria-describedby={confirmError && !confirmed ? 'bt-fp bt-confirm-error' : 'bt-fp'} /> The fingerprint matches: trust this key</label>
					{#if confirmError && !confirmed}<p id="bt-confirm-error" class="error">{confirmError}</p>{/if}
				{/if}
			</div>
		{/if}
		{@render text('user', '', true)}
		{@render text('folder', 'An existing folder. Empty: where the user lands.', true)}
		<fieldset>
			<legend>Signing in</legend>
			<label class="chk"><input type="radio" name="bt-auth" value="key" bind:group={d.auth} /> An SSH key that ServerDock makes (recommended)</label>
			<label class="chk"><input type="radio" name="bt-auth" value="password" bind:group={d.auth} /> A password</label>
		</fieldset>
		{#if d.auth === 'password'}
			<Field id="bt-password" label="Password" type="password" bind:value={d.password} error={errors.password} autocomplete="new-password" hint={keeps ? 'A password is saved and never shown. Leave this empty to keep it.' : 'Sealed with the master key; never shown again.'} />
		{:else}
			<p class="hint">{newKey ? 'A new key is made, because the server, the user or the host key changed: add its public half to the server again.' : 'After saving, add the public half that is shown to the server. The private half never leaves ServerDock.'}</p>
		{/if}
	{/if}
	<div class="actions">
		<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save target</button>
		<button type="button" onclick={() => !busy && onclose()} aria-disabled={busy ? 'true' : undefined}>Cancel</button>
	</div>
</form>

<style>
	fieldset {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.chk + .hint {
		margin-top: 0;
	}
	/* a fingerprint has nowhere to break */
	.long {
		overflow-wrap: anywhere;
	}
</style>
