<script lang="ts">
	import { screen } from '../../../../lib/screen.svelte';
	import Line from '../../../../lib/Line.svelte';
	import Empty from '../../../../lib/Empty.svelte';
	import Card from '../../../../lib/Card.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	// Settings > Registries (plan 0005 step 14): the sign-in details ServerDock sends when it pulls from a private
	// registry. A saved password is never shown or returned: Edit keeps it unless Replace is chosen.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import { listServers, type ServerRow } from '../../../../lib/servers';
	import { byteLength } from '../../../../lib/env';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import { REGISTRY_DOCS_URL, loadErrorMessage, type Registry, type RegistrySetInput } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	let registries: Registry[] | undefined = $state();
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let savedFocus = false;
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	// The form: closed, adding, or editing one host.
	let mode: 'closed' | 'add' | 'edit' = $state('closed');
	let host = $state('');
	let user = $state('');
	let pw = $state('');
	let replacePw = $state(false);
	let allowPrivate = $state(false);
	let hadSecret = $state(false);
	let errors: Record<string, string> = $state({});
	let busy = $state(false);
	let opener: HTMLElement | null = null;

	// Which servers a registry's credentials may be sent to (plan 0031 D5): this server always, others only when ticked.
	let remotes: ServerRow[] = $state([]);
	let srvDlg: Dialog | undefined = $state();
	let srvAlerts: Alerts | undefined = $state();
	let srvHost = $state('');
	let srvTicked: string[] = $state([]);
	let srvNames: string[] = $state([]);
	let srvError: string | null = $state(null);
	let srvBusy = $state(false);
	let srvSaved = false;

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<{ registries: Registry[] }>('registries.list', {}, c.signal);
			if (c !== ctrl) return;
			registries = out.registries;
			loadError = null;
			if (announce) status = `Updated. ${out.registries.length} ${out.registries.length === 1 ? 'registry' : 'registries'}.`;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		void load();
		// Only a convenience: without the list the servers control is not shown.
		listServers().then((o) => (remotes = o.servers.filter((x) => x.kind !== 'local' && x.state === 'enrolled')), () => {});
	});
	onDestroy(() => ctrl?.abort());

	const sentTo = (r: Registry) => r.servers ?? [];

	function openServers(r: Registry) {
		srvHost = r.host;
		srvTicked = [...sentTo(r)];
		// The enrolled servers, plus any the registry lists that are no longer enrolled (so they can be unticked).
		srvNames = [...new Set([...remotes.map((x) => x.name), ...sentTo(r)])].sort((a, b) => a.localeCompare(b));
		srvError = null;
		status = '';
		srvSaved = false;
		srvDlg?.open();
	}
	async function srvClosed() {
		srvError = null;
		if (srvSaved) {
			srvSaved = false;
			await tick();
			alerts?.focusStatus();
		}
	}
	async function saveServers(e: SubmitEvent) {
		e.preventDefault();
		if (srvBusy) return;
		srvBusy = true;
		srvError = null;
		const host = srvHost;
		const names = srvNames.filter((n) => srvTicked.includes(n));
		try {
			const out = await runAction<{ host: string; servers: string[] }>('registries.set_servers', { host, servers: names });
			registries = (registries ?? []).map((r) => (r.host === host ? { ...r, servers: out.servers ?? [] } : r));
			status = out.servers?.length ? `Saved. The credentials for ${host} may be sent to this server and ${out.servers.join(', ')}. It applies from the next pull there.` : `Saved. The credentials for ${host} go to this server only.`;
			srvSaved = true;
			srvDlg?.close();
		} catch (err) {
			{
				if (!(err instanceof ApiError)) throw err;
				if (err.status === 401) {
					await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
					return;
				}
				srvError = err.code === 'network' ? 'Could not reach the server. The list may or may not have been saved: close this and use Refresh to check.' : `Not saved: ${err.message.replace(/^[a-z_.]+:\s*/i, '')}`;
			}
			await tick();
			srvAlerts?.focus();
		} finally {
			srvBusy = false;
		}
	}

	const idOf = (k: string) => `g-${k}`;
	const LABELS: Record<string, string> = { host: 'Registry host', user: 'User name', pw: 'Password or token' };

	async function open(m: 'add' | 'edit', r?: Registry) {
		opener = document.activeElement as HTMLElement | null;
		mode = m;
		host = r?.host ?? '';
		user = r?.username ?? '';
		pw = '';
		replacePw = false;
		allowPrivate = r?.allow_private ?? false;
		hadSecret = r?.has_secret ?? false;
		errors = {};
		alert = null;
		links = [];
		status = '';
		await tick();
		dlg?.open();
	}
	/** The dialog went away (Cancel, Escape or a saved registry): the form is wiped, the password with it. */
	async function closed() {
		mode = 'closed';
		errors = {};
		alert = null;
		links = [];
		pw = '';
		if (savedFocus) {
			savedFocus = false;
			await tick();
			alerts?.focusStatus();
		}
	}
	async function pickReplace() {
		await tick();
		if (replacePw) document.getElementById('g-pw')?.focus();
		else pw = '';
	}

	function clear(e: Event) {
		const k = ((e.target as HTMLElement | null)?.id ?? '').replace(/^g-/, '');
		if (k in errors) {
			const { [k]: _gone, ...rest } = errors;
			errors = rest;
		}
	}

	async function fail(text: string, errs: Record<string, string>) {
		errors = errs;
		alert = text;
		links = Object.keys(errs).map((k) => ({ id: idOf(k), text: `${LABELS[k]}: ${errs[k]}` }));
		status = '';
		await tick();
		(mode === 'closed' ? alerts : dlgAlerts)?.focus();
	}

	/** Which field a refusal of registries.set is about: the server's words start with the thing it checked. */
	function fieldOfRefusal(msg: string): 'host' | 'user' | 'pw' {
		if (/password|secret|token/i.test(msg)) return 'pw';
		if (/user ?name/i.test(msg)) return 'user';
		return 'host';
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		const h = host.trim();
		const u = user.trim();
		if (mode === 'add') {
			if (!h) errs.host = 'Enter the host only, for example ghcr.io. No https:// and no path.';
			else if (/[\s/@]/.test(h) || h.includes('://')) errs.host = 'Enter the host only, for example ghcr.io. No https:// and no path.';
			else if (!/[.:]/.test(h) && h.toLowerCase() !== 'localhost') errs.host = 'That is not a registry host: it needs a dot, a port, or to be localhost.';
		}
		const typing = mode === 'add' || replacePw || !hadSecret;
		if (typing && pw !== '' && byteLength(pw) < 8) errs.pw = 'The password or token is at least 8 characters.';
		else if (typing && pw !== '' && u === '') errs.user = 'A password needs a user name.';
		else if (typing && pw === '' && u !== '' && !(mode === 'edit' && hadSecret)) errs.pw = 'Enter a password or token, or clear the user name to add a host without sign-in.';
		if (mode === 'edit' && hadSecret && !replacePw && u === '') errs.user = 'A saved password needs a user name. Tick Replace the saved password to remove or change it.';
		if (Object.keys(errs).length) {
			const n = Object.keys(errs).length;
			await fail(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`, errs);
			return;
		}
		const input: RegistrySetInput = { host: h, allow_private: allowPrivate };
		if (mode === 'edit' && hadSecret && !replacePw) {
			input.keep_secret = true;
			input.username = u;
		} else if (pw !== '') {
			input.username = u;
			input.secret = pw;
		}
		busy = true;
		alert = null;
		links = [];
		status = 'Saving…';
		try {
			const out = await runAction<{ registry: Registry; notice?: string }>('registries.set', input);
			const was = mode;
			pw = '';
			registries = [...(registries ?? []).filter((r) => r.host !== out.registry.host), out.registry].sort((a, b) => a.host.localeCompare(b.host));
			status = `${was === 'add' ? 'Added' : 'Saved'} ${out.registry.host}. ${out.notice ?? 'It applies to the next pull.'}`;
			savedFocus = was === 'add';
			dlg?.close();
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			if (err.code === 'network') {
				await fail('Could not reach the server. The registry may or may not have been saved: use Refresh to check before trying again.', {});
				return;
			}
			const f = fieldOfRefusal(err.message);
			const text = err.message.replace(/^[a-z_.]+:\s*/i, '');
			// The server's words, once, on the field; the summary says where to look and that nothing was saved.
			await fail(err.status === 503 ? `${text} Nothing was saved. Check the name, or try again in a minute.` : `${text} Nothing was saved.`, { [f]: err.status === 503 ? 'Could not look up this host. Nothing was saved.' : text });
		} finally {
			busy = false;
		}
	}

	async function remove(r: Registry) {
		const ok = await confirmDialog?.ask({
			title: `Delete the registry ${r.host}?`,
			lines: [
				`ServerDock forgets the saved user name and password for ${r.host}. Services that use images from it keep running, but their next deploy cannot pull private images until you add the registry again.`,
				'Deleting needs an admin sign-in.'
			],
			confirm: `Delete ${r.host}`,
			danger: true
		});
		if (!ok) {
			status = `Cancelled. ${r.host} was not deleted.`;
			return;
		}
		try {
			await runAction<{ host: string }>('registries.delete', { host: r.host });
			registries = (registries ?? []).filter((x) => x.host !== r.host);
			status = `Deleted ${r.host}`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			alert = err.code === 'network' ? 'Could not reach the server. The registry may or may not have been deleted: use Refresh to check.' : `Not deleted: ${err.message}`;
			links = [];
			await tick();
			alerts?.focus();
		}
	}
</script>

<SettingsSection section="Registries" />
<p class="note">Sign-in details for private image registries. ServerDock sends them only when it pulls an image from that host. Passwords are stored encrypted and are never shown again. Docker Hub is stored as docker.io.</p>

<Alerts error={mode === 'closed' ? alert : null} links={mode === 'closed' ? links : []} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the registries. {loadError}</p>
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if registries === undefined}
	<p class="note">Loading the registries…</p>
{:else}
	{#if registries.length === 0 && mode === 'closed'}
		<Empty icon="pkg" testid="registries-empty">
			<h2 id="empty-title">No registries yet</h2>
			<p>Public images need nothing here. Add a registry to pull private images from it, for example ghcr.io.</p>
			<p><button type="button" class="primary" onclick={(e) => { opener = e.currentTarget; void open('add'); }}>Add registry</button></p>
			<p><a class="docs" href={REGISTRY_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about private registries (opens GitHub)</a></p>
		</Empty>
	{:else}
		<Card id="registry-list" title="All registries">
			{#snippet actions()}
				{#if mode === 'closed'}<button type="button" class="primary" onclick={() => open('add')}>Add registry</button>{/if}
			{/snippet}
		{#if registries.length > 0 && !screen.wide}
			<ul class="rows-phone" role="list" aria-label="Registries" data-testid="registries">
				{#each registries as r (r.host)}
					<li data-registry={r.host}>
						<Line
							about="for {r.host}"
							menu={[
								...(remotes.length > 0 || sentTo(r).length > 0 ? [{ label: 'Servers', onpick: () => { opener = document.activeElement as HTMLElement; openServers(r); } }] : []),
								{ label: 'Edit', onpick: () => { opener = document.activeElement as HTMLElement; void open('edit', r); } },
								{ label: 'Delete', danger: true, onpick: () => remove(r) }
							]}
							facts={[r.username || 'no user', r.has_secret ? 'password set' : 'password not set', r.allow_private ? 'private addresses allowed' : 'private addresses blocked', sentTo(r).length ? `sent to this server, ${sentTo(r).join(', ')}` : 'sent to this server only', `updated ${absolute(r.updated_at)}`]}
						>
							{#snippet name()}<code>{r.host}</code>{/snippet}
						</Line>
					</li>
				{/each}
			</ul>
		{:else if registries.length > 0}
			<table class="s64" data-testid="registries">
				<caption class="sr">Registries</caption>
				<thead>
					<tr>
						<th scope="col">Host</th>
						<th scope="col">User</th>
						<th scope="col">Password</th>
						<th scope="col">Private addresses</th>
						<th scope="col">Sent to</th>
						<th scope="col">Updated</th>
						<th scope="col"><span class="sr">Actions</span></th>
					</tr>
				</thead>
				<tbody>
					{#each registries as r (r.host)}
						<tr data-registry={r.host}>
							<th scope="row"><code>{r.host}</code></th>
							<td data-label="User">{r.username || 'None'}</td>
							<td data-label="Password"><span class="nowrap"><span aria-hidden="true">{r.has_secret ? '●' : '○'}</span> {r.has_secret ? 'Set' : 'Not set'}</span></td>
							<td data-label="Private addresses"><span class="nowrap">{#if r.allow_private}<StatusIcon name="warn" />{:else}<span aria-hidden="true">●</span>{/if} {r.allow_private ? 'Allowed' : 'Blocked'}</span></td>
							<td data-label="Sent to">{sentTo(r).length ? `This server, ${sentTo(r).join(', ')}` : 'This server only'}</td>
							<td data-label="Updated">{absolute(r.updated_at)}</td>
							<td class="nolabel">
								{#if remotes.length > 0 || sentTo(r).length > 0}<button type="button" onclick={(e) => { opener = e.currentTarget; openServers(r); }}>Servers<span class="sr"> for {r.host}</span></button>{/if}
									<button type="button" onclick={(e) => { opener = e.currentTarget; void open('edit', r); }}>Edit<span class="sr"> {r.host}</span></button>
								<button type="button" onclick={() => remove(r)}>Delete<span class="sr"> {r.host}</span></button>
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		{/if}
		</Card>
	{/if}

{/if}

<Dialog bind:this={dlg} title={mode === 'add' ? 'Add registry' : `Edit ${host}`} onclose={closed}>
	<Alerts error={alert} {links} bind:this={dlgAlerts} />
	<form novalidate onsubmit={save} oninput={clear}>
				<Field id={idOf('host')} label="Registry host" bind:value={host} autocomplete="off" readonly={mode === 'edit'} error={errors.host} hint={mode === 'edit' ? 'The host cannot be changed. Delete this entry and add a new one to use another host.' : 'For example ghcr.io or registry.example.com:5000. No https:// and no path.'} />
				<Field id={idOf('user')} label="User name (optional)" bind:value={user} autocomplete="off" error={errors.user} />
				{#if mode === 'edit' && hadSecret}
					<label class="chk"><input type="checkbox" id="g-replace" bind:checked={replacePw} onchange={pickReplace} aria-describedby="g-replace-h" /> Replace the saved password</label>
					<p id="g-replace-h" class="hint">{replacePw ? 'The password you type below replaces the saved one when you save. Leave it and the user name empty to remove the saved sign-in.' : 'Unticked: the saved password stays as it is and no password field is needed.'}</p>
				{/if}
				{#if mode === 'add' || replacePw || !hadSecret}
					<Field id={idOf('pw')} label={mode === 'edit' ? 'New password or token' : 'Password or token'} bind:value={pw} type="password" autocomplete="new-password" error={errors.pw} hint="Use a pull-only, least-privilege token, not an account password. Stored encrypted. It is never shown again." />
				{/if}
				<label class="chk"><input type="checkbox" id="g-priv" bind:checked={allowPrivate} aria-describedby="g-priv-w" /> Allow private addresses</label>
				<p id="g-priv-w" class={['hint', { strong: allowPrivate }]}>
					{#if allowPrivate}
						<StatusIcon name="warn" /> On: this host may resolve to a private address. Tick this only for a registry you run yourself on your own network: the password is sent to whatever answers there.
					{:else}
						Off: ServerDock refuses a registry whose name resolves to a private or local address, so a mistyped host cannot send your password into your own network. If you turn it on, the password is sent to whatever answers at that address.
					{/if}
				</p>
				<div class="actions">
					<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : mode === 'add' ? 'Add registry' : 'Save changes'}</button>
					<button type="button" onclick={() => dlg?.close()}>Cancel</button>
				</div>
			</form>
</Dialog>

<Dialog bind:this={srvDlg} title={`Servers allowed to use ${srvHost}`} onclose={srvClosed}>
	<Alerts error={srvError} bind:this={srvAlerts} />
	<form novalidate onsubmit={saveServers}>
		<p class="hint">The credentials for {srvHost} are sealed on this server. They are sent to another server only when you tick it here, and only to pull an image for a service that runs there.</p>
		<fieldset class="srv" data-testid="registry-servers">
			<legend>Servers allowed to use these credentials</legend>
			<label class="chk"><input type="checkbox" checked disabled aria-describedby="srv-local-h" /> This server</label>
			<p id="srv-local-h" class="hint">Always allowed.</p>
			{#each srvNames as n (n)}
				<label class="chk"><input type="checkbox" value={n} bind:group={srvTicked} /> {n}{#if !remotes.some((x) => x.name === n)}{' '}<span class="hint">(no longer enrolled)</span>{/if}</label>
			{/each}
		</fieldset>
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={srvBusy ? 'true' : undefined}>{srvBusy ? 'Saving…' : 'Save servers'}</button>
			<button type="button" onclick={() => srvDlg?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.srv {
		border: 0;
		padding: 0;
		margin: 0 0 1rem;
	}
	.srv legend {
		font-weight: 700;
		padding: 0;
		margin: 0 0 0.25rem;
	}
	.srv .chk {
		display: flex;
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
	.strong {
		font-weight: 600;
		color: var(--text);
	}
	.docs {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.nowrap {
		white-space: nowrap;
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
	thead th {
		background: var(--surface);
	}
	td.nolabel {
		white-space: nowrap;
	}
	/* Wide, the list keeps the card's own edges and its actions stand at the end of the row. */
	@media (min-width: 64rem) {
		table {
			margin: 0;
		}
		tr > :first-child {
			padding-left: 0;
		}
		tr > :last-child {
			padding-right: 0;
		}
		tbody tr:last-child > * {
			border-bottom: 0;
		}
		td.nolabel {
			width: 1%;
			text-align: right;
		}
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
		tbody th[scope='row'] {
			font-weight: 700;
			margin: 0 0 0.25rem;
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
	.rows-phone {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.rows-phone li {
		padding: 0.875rem 0;
		border-top: 1px solid var(--line);
	}
	.rows-phone li:first-child {
		border-top: 0;
		padding-top: 0;
	}
</style>
