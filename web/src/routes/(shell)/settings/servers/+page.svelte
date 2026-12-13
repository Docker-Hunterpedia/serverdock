<script lang="ts">
	// Settings > Servers (plan 0028 D7): the servers that may connect to this hub. "Add server" issues a one-time
	// enrollment token and shows, once, the command to run on the new server; closing the dialog clears it from memory.
	// Revoke closes a server's connection and refuses its certificate. Remote servers are read-only for now.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import { ApiError, runAction, signedOutReason, withStepUp } from '../../../../lib/api';
	import { copyText } from '../../../../lib/copy';
	import { loadErrorMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	type Server = {
		name: string;
		state: 'pending' | 'enrolled' | 'revoked';
		token_expires_at?: string;
		cert_not_after?: string;
		enrolled_at?: string;
		enrolled_from?: string;
		connected: boolean;
		connected_since?: string;
		agent_version?: string;
		created_at: string;
	};
	type Added = { name: string; token: string; expires_at: string; ca_fingerprint: string; command: string; reenroll: boolean };

	const GUIDE_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/add-a-server.md';
	const NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/;

	let servers: Server[] | undefined = $state();
	let enabled = $state(true);
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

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

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<{ servers: Server[]; enabled: boolean }>('servers.list', {}, c.signal);
			if (c !== ctrl) return;
			servers = out.servers ?? [];
			enabled = out.enabled;
			loadError = null;
			if (announce) status = `Updated. ${servers.length} ${servers.length === 1 ? 'server' : 'servers'}.`;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	function stateOf(s: Server): { symbol: string; word: string } {
		if (s.state === 'revoked') return { symbol: '◌', word: 'Revoked' };
		if (s.state === 'pending') {
			const expired = s.token_expires_at && new Date(s.token_expires_at).getTime() <= Date.now();
			return expired ? { symbol: '◌', word: 'Token expired' } : { symbol: '○', word: 'Waiting to enroll' };
		}
		return s.connected ? { symbol: '●', word: 'Connected' } : { symbol: '○', word: 'Enrolled, not connected' };
	}

	function openAdd(forName = '', again = false) {
		name = forName;
		reenroll = again;
		minutes = '60';
		alert = null;
		status = '';
		dlg?.open();
	}
	/** The dialog went away: the token and command are wiped with it. */
	function wipe() {
		added = undefined;
		name = '';
		reenroll = false;
		minutes = '60';
		errors = {};
		dlgError = null;
		dlgLinks = [];
		dlgStatus = '';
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
			added = await withStepUp(() => runAction<Added>('servers.add', { name: n, expires_minutes: m, reenroll }));
			dlgStatus = 'Token made. It is shown once.';
			void load();
			await tick();
			document.getElementById('enroll-heading')?.focus();
		} catch (err) {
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

	async function copyCommand() {
		dlgStatus = added && (await copyText(added.command)) ? 'Command copied.' : 'Could not copy. Select the command and copy it yourself.';
	}

	async function revoke(s: Server) {
		const ok = await confirmDialog?.ask({
			title: `Revoke ${s.name}?`,
			lines: [
				`${s.name} is disconnected now and its certificate is refused from then on. To bring it back, add it again and enroll it with a new token.`,
				'Revoking needs a recent sign-in.'
			],
			confirm: `Revoke ${s.name}`,
			danger: true
		});
		if (!ok) {
			status = `Cancelled. ${s.name} was not revoked.`;
			return;
		}
		try {
			const out = await withStepUp(() => runAction<{ name: string; disconnected: boolean }>('servers.revoke', { name: s.name }));
			status = `Revoked ${out.name}.${out.disconnected ? ' Its connection was closed.' : ''}`;
			await load();
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			alert = err.code === 'network' ? 'Could not reach ServerDock. The server may or may not have been revoked: use Refresh to check.' : `Not revoked: ${err.message}`;
			await tick();
			alerts?.focus();
		}
	}
</script>

<SettingsSection section="Servers" description="Other servers that report to this one. Each enrolls once with a one-time token and then connects with its own certificate. Remote servers are read-only for now: the panel can show their logs." />

<Alerts error={alert} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the servers. {loadError}</p>
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if servers === undefined}
	<p class="note">Loading the servers…</p>
{:else}
	{#if !enabled}
		<section class="panel" aria-labelledby="off-title" data-testid="servers-off">
			<h2 id="off-title">Remote servers are turned off</h2>
			<p>This server does not accept other servers yet. Start ServerDock with <code>--agent-listen :7443</code> and <code>--agent-san</code> set to the name other servers use to reach it, then open port 7443 to them.</p>
			<p><a class="docs" href={GUIDE_URL} target="_blank" rel="noopener noreferrer">How to add a server (opens GitHub)</a></p>
		</section>
	{/if}
	<div class="toolbar">
		<button type="button" class="primary" onclick={() => openAdd()} disabled={!enabled}>Add server…</button>
		<button type="button" onclick={() => load(true)}>Refresh</button>
	</div>
	{#if servers.length === 0}
		<section class="panel" aria-labelledby="empty-title" data-testid="servers-empty">
			<h2 id="empty-title">Only this server so far</h2>
			<ol class="steps">
				<li>Choose <strong>Add server…</strong> and give the new server a name.</li>
				<li>Run the command it shows on the new server (it needs the <code>serverdock</code> binary).</li>
				<li>Start <code>serverdock agent</code> there. It shows up here as Connected.</li>
			</ol>
			<p><a class="docs" href={GUIDE_URL} target="_blank" rel="noopener noreferrer">Read the guide (opens GitHub)</a></p>
		</section>
	{:else}
		<table data-testid="servers">
			<caption>Servers</caption>
			<thead>
				<tr>
					<th scope="col">Name</th>
					<th scope="col">State</th>
					<th scope="col">Certificate expires</th>
					<th scope="col">Enrolled</th>
					<th scope="col"><span class="sr">Actions</span></th>
				</tr>
			</thead>
			<tbody>
				{#each servers as s (s.name)}
					{@const st = stateOf(s)}
					<tr data-server={s.name}>
						<th scope="row"><code>{s.name}</code></th>
						<td data-label="State">
							<span class="nowrap"><span aria-hidden="true">{st.symbol}</span> {st.word}</span>
							{#if s.state === 'pending' && s.token_expires_at}<span class="sub">Token works until {absolute(s.token_expires_at)}</span>{/if}
							{#if s.connected && s.agent_version}<span class="sub">Agent {s.agent_version}{s.connected_since ? `, since ${absolute(s.connected_since)}` : ''}</span>{/if}
						</td>
						<td data-label="Certificate expires">{s.cert_not_after ? absolute(s.cert_not_after) : 'None'}</td>
						<td data-label="Enrolled">{s.enrolled_at ? `${absolute(s.enrolled_at)}${s.enrolled_from ? ` from ${s.enrolled_from}` : ''}` : 'Not yet'}</td>
						<td class="nolabel">
							{#if s.state === 'enrolled'}
								<button type="button" onclick={() => openAdd(s.name, true)} disabled={!enabled}>Re-enroll<span class="sr"> {s.name}</span></button>
							{:else}
								<button type="button" onclick={() => openAdd(s.name, false)} disabled={!enabled}>New token<span class="sr"> for {s.name}</span></button>
							{/if}
							{#if s.state !== 'revoked'}
								<button type="button" onclick={() => revoke(s)}>Revoke<span class="sr"> {s.name}</span></button>
							{/if}
						</td>
					</tr>
				{/each}
			</tbody>
		</table>
	{/if}
{/if}

<Dialog bind:this={dlg} title={added ? `Enroll ${added.name}` : 'Add server'} onclose={wipe}>
	<Alerts error={dlgError} links={dlgLinks} status={dlgStatus} bind:this={dlgAlerts} />
	{#if added}
		<div role="group" aria-labelledby="enroll-heading">
			<h3 id="enroll-heading" tabindex="-1">Run this on {added.name}</h3>
			<p>It is shown only once. The token works once, until {absolute(added.expires_at)}.{added.reenroll ? ' Using it replaces the server’s current certificate.' : ''}</p>
			<pre class="cmd" aria-label="Command to run on {added.name}"><code>{added.command}</code></pre>
			<p><button type="button" onclick={copyCommand}>Copy command</button></p>
			<p class="hint">Then start <code>serverdock agent</code> with the same <code>--server</code> and <code>--ca-fingerprint</code>. Hub CA: <code class="fp">{added.ca_fingerprint}</code></p>
		</div>
		<div class="actions"><button type="button" class="primary" onclick={() => dlg?.close()}>I have copied it</button></div>
	{:else}
		<form onsubmit={add} aria-busy={busy} novalidate>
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
			<label class="chk"><input type="checkbox" id="server-reenroll" bind:checked={reenroll} aria-describedby="server-reenroll-h" /> Re-enroll</label>
			<p id="server-reenroll-h" class="hint">Only for a server that is already enrolled and lost its key or was rebuilt. Whoever uses the token takes the name over.</p>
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
	.toolbar {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin: 0 0 1rem;
	}
	.panel {
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		padding: 1rem 1.125rem;
		background: var(--surface-soft);
		margin: 0 0 1rem;
	}
	.panel h2 {
		margin-top: 0;
	}
	.steps {
		margin: 0 0 0.75rem;
		padding-left: 1.25rem;
	}
	.steps li {
		margin: 0 0 0.375rem;
	}
	.docs {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.cmd {
		margin: 0 0 0.75rem;
		padding: 0.75rem;
		overflow-x: auto;
		background: var(--surface-soft);
		border: 1px solid var(--line);
		border-radius: 0.5625rem;
		font-size: 0.875rem;
	}
	.fp {
		overflow-wrap: anywhere;
	}
	.sub {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.nowrap {
		white-space: nowrap;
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
	table {
		width: 100%;
		border-collapse: collapse;
		margin: 0 0 1rem;
	}
	caption {
		text-align: left;
		font-weight: 700;
		padding: 0.5rem 0;
	}
	th,
	td {
		text-align: left;
		vertical-align: top;
		padding: 0.5rem 0.75rem;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	td.nolabel {
		white-space: nowrap;
	}
	td.nolabel button + button {
		margin-left: 0.5rem;
	}
	@media (max-width: 63.99rem) {
		table,
		tbody,
		tr,
		th,
		td,
		caption {
			display: block;
		}
		thead {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
		}
		tr {
			border: 1px solid var(--line);
			border-radius: 0.75rem;
			padding: 0.75rem 1rem;
			background: var(--surface);
			margin: 0 0 0.75rem;
		}
		th,
		td {
			border: 0;
			padding: 0.25rem 0;
		}
		td::before {
			content: attr(data-label);
			display: block;
			color: var(--muted);
		}
		td.nolabel::before {
			display: none;
		}
		td.nolabel {
			white-space: normal;
		}
	}
</style>
