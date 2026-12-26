<script lang="ts">
	// The Add server and Re-enroll dialog (plans 0028 D7 and 0031 D12), shared by the Servers page and a server's page. It issues a
	// one-time enrollment token and shows, once, the command to run on the new server; closing the dialog clears it from memory.
	// Re-enrolling also clears the server's saved app network and the registries it may use (D5), so the dialog names them.
	import { goto } from '$app/navigation';
	import { tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled, runAction, signedOutReason, withStepUp } from './api';
	import { copyText } from './copy';
	import { holdWhile } from './leave';
	import { sshCommand } from './servers';
	import type { Registry } from './services';
	import { absolute } from './time';

	type Added = { name: string; token: string; expires_at: string; ca_fingerprint: string; command: string; reenroll: boolean; server_url?: string };
	type Props = { onadded?: (a: { name: string; reenroll: boolean }) => void };
	let { onadded }: Props = $props();

	const NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/;

	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let dlgError: string | null = $state(null);
	let dlgLinks: { id: string; text: string }[] = $state([]);
	let dlgStatus = $state('');
	let name = $state('');
	let minutes = $state('60');
	let reenroll = $state(false);
	let errors: Record<string, string> = $state({});
	let added: Added | undefined = $state();
	let busy = $state(false);
	holdWhile(
		() => busy && !added,
		() => (dlgStatus = 'Wait for the token: it is shown once.')
	);
	// How the command is shown: over SSH from a Linux machine with serverdock (the default), or typed on the server itself.
	let how = $state('ssh');
	let edge = $state(false);
	let view = $state(false);
	// The dialog's name is fixed when it opens (it does not change while the box is ticked).
	let heading = $state('Add server');
	// The registries that may send their credentials to servers (read when the dialog opens). undefined: not read; null: could not be read.
	let registries: Registry[] | null | undefined = $state();

	/** The registries re-enrolling this name will clear: the ones that list it. */
	const clearing = $derived((registries ?? []).filter((r) => (r.servers ?? []).some((s) => s.toLowerCase() === name.trim().toLowerCase())));

	/** The registries part of the clears sentence ('' while they are being read); shown in the box and said once in the status region. */
	const clearsText = $derived(
		registries === undefined
			? ''
			: registries === null
				? 'Could not read the registries, so it is not known which of them list this server. Any that do will be cleared.'
				: clearing.length > 0
					? `It also stops using the credentials of ${clearing.length === 1 ? 'this registry' : 'these registries'} until you allow it again under Settings › Registries: ${clearing.map((r) => r.host).join(', ')}.`
					: 'No registry lists this server, so none is cleared.'
	);
	/** Said once, through the dialog's status region, when the registries are known and the box is ticked. */
	function sayClears() {
		if (reenroll && clearsText && !added) dlgStatus = `Re-enrolling clears what was recorded about this server. ${clearsText}`;
	}

	export function open(forName = '', again = false) {
		name = forName;
		reenroll = again;
		heading = again && forName ? `Re-enroll ${forName}` : 'Add server';
		minutes = '60';
		registries = undefined;
		dlg?.open();
		runAction<{ registries: Registry[] }>('registries.list', {}).then(
			(r) => {
				registries = r.registries;
				sayClears();
			},
			() => {
				registries = null;
				sayClears();
			}
		);
	}
	/** The dialog went away: the token and command are wiped with it. */
	function wipe() {
		added = undefined;
		how = 'ssh';
		edge = false;
		view = false;
		name = '';
		reenroll = false;
		minutes = '60';
		errors = {};
		dlgError = null;
		dlgLinks = [];
		dlgStatus = '';
		registries = undefined;
	}
	async function dlgFail(msg: string, l: { id: string; text: string }[] = []) {
		dlgError = msg;
		dlgLinks = l;
		dlgStatus = '';
		await tick();
		dlgAlerts?.focus();
	}

	async function add(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		errors = {};
		dlgError = null;
		const n = name.trim();
		const m = Number(minutes);
		if (!NAME_RE.test(n)) errors.name = 'Use 1 to 64 letters, digits, _ . or -.';
		else if (n.toLowerCase() === 'local') errors.name = '“local” is this server’s own name. Choose another.';
		if (Object.keys(errors).length) return dlgFail('Fix the highlighted field.', [{ id: 'server-name', text: 'Name' }]);
		busy = true;
		dlgStatus = 'Making the enrollment token…';
		try {
			added = await withStepUp(() => runAction<Added>('servers.add', { name: n, expires_minutes: m, reenroll }), `to make an enrollment token for ${n}`, 'Make the token');
			dlgStatus = 'Token made. It is shown once.';
			onadded?.({ name: added.name, reenroll: added.reenroll });
			await tick();
			document.getElementById('enroll-heading')?.focus();
		} catch (err) {
			if (err instanceof Cancelled) return void (dlgStatus = 'Cancelled. No token was made.');
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			if (err.code === 'network') return dlgFail('Could not reach ServerDock. A token may or may not have been made: if the server shows as waiting, add it again for a new one.');
			if (err.status === 409) {
				errors.name = 'This server is already enrolled.';
				return dlgFail('This server is already enrolled. Tick “Re-enroll” to replace its certificate, or choose another name.', [{ id: 'server-reenroll', text: 'Re-enroll' }]);
			}
			const text = err.message.replace(/^[a-z_.]+:\s*/i, '');
			await dlgFail(`${text} No token was made.`);
		} finally {
			busy = false;
		}
	}

	/** Escape or a click outside while the command is shown: it would be lost, so say how to close. */
	async function refused() {
		dlgStatus = '';
		await tick();
		dlgStatus = 'The command is shown only once. Copy it, then choose “I have copied it”.';
	}
	const shown = $derived(added ? (how === 'ssh' ? sshCommand({ token: added.token, server_url: added.server_url ?? '', ca_fingerprint: added.ca_fingerprint }, edge, view) : added.command) : '');
	async function copyCommand() {
		dlgStatus = added && (await copyText(shown)) ? 'Command copied.' : 'Could not copy. Select the command and copy it yourself.';
	}
</script>

<Dialog bind:this={dlg} title={added ? `Enroll ${added.name}` : heading} dismissable={!added} onrefuse={refused} onclose={wipe}>
	<Alerts error={dlgError} links={dlgLinks} status={dlgStatus} bind:this={dlgAlerts} />
	{#if added}
		<div role="group" aria-labelledby="enroll-heading">
			<h3 id="enroll-heading" tabindex="-1">Run this on {added.name}</h3>
			<p>It is shown only once. The token works once, until {absolute(added.expires_at)}.{added.reenroll ? ' Using it replaces the server’s current certificate.' : ''}</p>
			<fieldset class="how">
				<legend>How to install the agent</legend>
				<label class="chk"><input type="radio" name="how" value="ssh" bind:group={how} /> Over SSH</label>
				<label class="chk"><input type="radio" name="how" value="here" bind:group={how} /> On the server itself</label>
			</fieldset>
			{#if how === 'ssh'}
				<p class="hint">Run this on a Linux machine that has <code>serverdock</code> (this server works), with your SSH access to {added.name}. Replace <code>USER@HOST</code> and <code>SHA256:...</code>, the host key fingerprint from your provider's console (or drop <code>--host-key</code> if the host is already in your known_hosts).{added.server_url ? '' : ' This server does not know its own address: replace HUB_ADDRESS in the command with the address agents use to reach it.'} ServerDock never sees your SSH login: it only prints this command.</p>
				<label class="chk"><input type="checkbox" bind:checked={edge} aria-controls="enroll-cmd" onchange={() => (dlgStatus = edge ? 'The command now includes --proxy.' : 'The command no longer includes --proxy.')} /> It serves domains (an edge server)</label>
				<label class="chk"><input type="checkbox" bind:checked={view} aria-controls="enroll-cmd" onchange={() => (dlgStatus = view ? 'The command now includes --docker-page=view.' : 'The command no longer includes --docker-page=view.')} /> Show everything Docker holds there</label>
			{:else}
				<p class="hint">Run this on {added.name}, as the user the agent runs as. If it serves domains, start the agent with <code>--proxy</code> as well.</p>
			{/if}
			<pre class="cmd" id="enroll-cmd"><code>{shown}</code></pre>
			<p><button type="button" onclick={copyCommand}>Copy command</button></p>
			<p class="hint">{how === 'ssh' ? 'The agent is installed as a service and starts by itself.' : 'Then start the agent with the same --server and --ca-fingerprint.'} ServerDock’s CA fingerprint: <code class="fp">{added.ca_fingerprint}</code></p>
		</div>
		<div class="actions"><button type="button" class="primary" onclick={() => dlg?.close()}>I have copied it</button></div>
	{:else}
		<form onsubmit={add} aria-busy={busy} novalidate data-hold={busy}>
			<Field id="server-name" label="Name" bind:value={name} autocomplete="off" hint="Letters, digits, _ . or -, for example web-2." error={errors.name} />
			<div class="field">
				<label for="server-expiry">The token works for</label>
				<select id="server-expiry" bind:value={minutes}>
					<option value="15">15 minutes</option>
					<option value="60">1 hour</option>
					<option value="240">4 hours</option>
					<option value="1440">24 hours</option>
				</select>
			</div>
			<label class="chk"><input type="checkbox" id="server-reenroll" bind:checked={reenroll} onchange={sayClears} aria-describedby="server-reenroll-h server-reenroll-clears" /> Re-enroll</label>
			<p id="server-reenroll-h" class="hint">Only for a server that is already enrolled and lost its key or was rebuilt. Whoever uses the token takes the name over.</p>
			<div id="server-reenroll-clears" data-testid="reenroll-clears">
				{#if reenroll}
					<p class="hint clears">
						<StatusIcon name="warn" /> Re-enrolling clears what ServerDock recorded about this server: its Docker identity, its app network and its projects’ addresses. They are recorded again when it connects.
						{clearsText || 'Checking which registries it may use…'}
					</p>
				{/if}
			</div>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Making the token…' : 'Make token…'}</button>
				<button type="button" onclick={() => dlg?.close()}>Cancel</button>
			</div>
		</form>
	{/if}
</Dialog>

<style>
	h3:focus {
		outline: none;
	}
	.cmd {
		margin: 0 0 0.75rem;
		padding: 0.75rem;
		white-space: pre-wrap; /* wrapped, never a scroll region: readable at 320 px and by keyboard */
		overflow-wrap: anywhere;
		background: var(--surface-soft);
		border: 1px solid var(--line);
		border-radius: 0.5625rem;
		font-size: 0.875rem;
	}
	.how {
		border: 0;
		padding: 0;
		margin: 0 0 0.5rem;
	}
	.how legend {
		font-weight: 600;
	}
	.fp {
		overflow-wrap: anywhere;
	}
	select {
		display: block;
		min-height: var(--target);
		padding: 0.5rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.clears {
		color: var(--text);
	}
</style>
