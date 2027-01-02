<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	import Card from '../../../../../lib/Card.svelte';
	// Settings > Security > API tokens (mockup 02). "Create a token…" is a two-step dialog: the form, then the token shown once
	// with Copy and "I have copied it". Closing the dialog clears the token from memory.
	import { getContext, tick } from 'svelte';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import Mark from '../../../../../lib/Mark.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import { ApiError, runAction, type TokenCreated, type TokenRow } from '../../../../../lib/api';
	import { isAdmin } from '../../../../../lib/me.svelte';
	import { copyText } from '../../../../../lib/copy';
	import { holdWhile } from '../../../../../lib/leave';
	import type { Mark as MarkInfo } from '../../../../../lib/mark';
	import { focusAfterRemoval, type SecView } from '../../../../../lib/secview.svelte';
	import { listProjects, MCP_DOCS_URL } from '../../../../../lib/services';
	import { absolute } from '../../../../../lib/time';

	const view = getContext<SecView>('sec');
	const tokens = $derived(view.tokens);

	function tokenState(t: TokenRow): MarkInfo {
		if (t.revoked) return { symbol: '◌', word: 'Revoked' };
		if (new Date(t.expires_at).getTime() <= Date.now()) return { icon: 'warn', word: 'Expired' };
		return { symbol: '●', word: 'Active' };
	}

	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let dlgError: string | null = $state(null);
	let dlgLinks: { id: string; text: string }[] = $state([]);
	let dlgStatus = $state('');
	let tokenName = $state('');
	let tokenScope = $state('read');
	let canAsk = $state(false);
	let uploadApp = $state('');
	// Logs for AI clients (plan 0047): off, no project chosen, and the box that says it was read.
	let readLogs = $state(false);
	let projects: string[] | undefined = $state();
	let projectsError = $state('');
	let logProjects: string[] = $state([]);
	let understood = $state(false);
	const sendsLogs = $derived(readLogs && tokenScope === 'read' && isAdmin());
	let preset = $state('90');
	let customDays = $state('');
	let tokenErrors: Record<string, string> = $state({});
	let created: TokenCreated | undefined = $state();
	let busyToken = $state(false);
	holdWhile(
		() => busyToken && !created,
		() => (dlgStatus = 'Wait for the token: it is shown once.')
	);

	const SCOPES = [
		['read', 'Read', 'Can only look.'],
		['write', 'Write', 'Can change non-sensitive things.'],
		['admin', 'Admin', 'Can do everything an API token may.']
	] as const;

	function openCreate() {
		view.begin();
		// An answer that arrived after the dialog was closed must not be what it opens with.
		wipe();
		dlg?.open();
	}
	async function loadProjects() {
		if (projects) return;
		projectsError = '';
		try {
			projects = await listProjects();
		} catch {
			projectsError = 'The projects could not be read. Untick and tick the box to try again.';
		}
	}
	function wipe() {
		created = undefined; // the token is gone from memory with the dialog
		tokenName = '';
		tokenScope = 'read';
		canAsk = false;
		uploadApp = '';
		readLogs = false;
		projects = undefined;
		projectsError = '';
		logProjects = [];
		understood = false;
		preset = '90';
		customDays = '';
		tokenErrors = {};
		dlgError = null;
		dlgLinks = [];
		dlgStatus = '';
	}
	async function dlgFail(msg: string, l: { id: string; text: string }[] = []) {
		dlgError = msg;
		dlgLinks = l;
		await tick();
		dlgAlerts?.focus();
	}
	async function createToken(e: SubmitEvent) {
		e.preventDefault();
		if (busyToken) return;
		tokenErrors = {};
		dlgError = null;
		const days = Number(preset === 'custom' ? customDays : preset);
		if (!tokenName.trim()) tokenErrors.name = 'Say what the token is for.';
		if (!Number.isInteger(days) || days < 1 || days > 365) tokenErrors.days = 'Enter a whole number of days from 1 to 365.';
		if (sendsLogs && (logProjects.length < 1 || logProjects.length > 20)) tokenErrors.projects = 'Choose 1 to 20 projects.';
		if (sendsLogs && !understood) tokenErrors.understood = 'Tick “I understand what is sent”.';
		if (Object.keys(tokenErrors).length)
			return dlgFail('Fix the highlighted fields.', [
				...(tokenErrors.name ? [{ id: 'token-name', text: 'Name' }] : []),
				...(tokenErrors.projects ? [{ id: 'token-log-projects', text: 'Projects whose logs it may read' }] : []),
				...(tokenErrors.understood ? [{ id: 'token-logs-understood', text: 'I understand what is sent' }] : []),
				...(tokenErrors.days ? [{ id: 'token-days', text: 'Expires in (days)' }] : [])
			]);
		const upload_service = tokenScope === 'write' && isAdmin() ? uploadApp.trim() : '';
		busyToken = true;
		dlgStatus = 'Creating the token…';
		try {
			created = await runAction<TokenCreated>('tokens.create', { name: tokenName.trim(), scope: tokenScope, expires_in_days: days, ...(canAsk && tokenScope === 'read' ? { can_propose: true } : {}), ...(sendsLogs ? { can_read_logs: true, log_projects: logProjects } : {}), ...(upload_service ? { upload_service } : {}) });
			dlgStatus = 'Token created. It is shown once.';
			view.tokens = (await runAction<{ tokens: TokenRow[] }>('tokens.list')).tokens;
			await tick();
			document.getElementById('new-token-heading')?.focus();
		} catch (err) {
			dlgStatus = '';
			// A refusal about the app (unknown, a database, on another server) stays by the form.
			if (upload_service && err instanceof ApiError && [400, 404, 409].includes(err.status)) {
				tokenErrors.app = err.message;
				return void dlgFail(err.message, [{ id: 'token-app', text: 'Only upload to one app' }]);
			}
			dlg?.close();
			busyToken = false;
			await view.handle(err);
		} finally {
			busyToken = false;
		}
	}
	async function copyToken() {
		dlgStatus = created && (await copyText(created.token)) ? 'Token copied.' : 'Could not copy. Select the token and copy it yourself.';
	}
	async function revokeToken(t: TokenRow, index: number) {
		view.begin();
		const ok = await view.confirm!.ask({
			title: 'Revoke this token?',
			lines: [`"${t.name}" (sd_${t.prefix}…, ${t.scope}). Anything using it stops working at once. This cannot be undone.`],
			confirm: 'Revoke token'
		});
		if (!ok) return;
		try {
			await runAction('tokens.revoke', { id: t.id });
			view.tokens = view.tokens.map((x) => (x.id === t.id ? { ...x, revoked: true } : x));
			view.status = `Token "${t.name}" revoked.`;
			if (!view.unrecorded) await focusAfterRemoval('tokens', index);
		} catch (e) {
			await view.handle(e);
		}
	}
</script>

<div data-table="tokens">
<Card id="tokens" headingId="tokens-heading" title="API tokens">
	{#snippet actions()}
		<button type="button" class="primary" onclick={openCreate}>Create a token…</button>
	{/snippet}
	<p class="hint">A token lets a script or an AI client call ServerDock without your password. It can never change credentials or run destructive actions.</p>
	<p class="hint">For an AI client, create a Read token and use the MCP endpoint at <code>/mcp</code>. <a href={MCP_DOCS_URL} target="_blank" rel="noopener noreferrer">How to connect an AI client (opens the website)</a></p>
	<ResponsiveTable
		caption="API tokens"
		hideCaption
		columns={[
			{ key: 'name', label: 'Name' },
			{ key: 'prefix', label: 'Prefix', phone: 'detail' },
			{ key: 'scope', label: 'Access', phone: 'row' },
			{ key: 'expires', label: 'Expires', phone: 'row' },
			{ key: 'used', label: 'Last used', phone: 'row' },
			{ key: 'state', label: 'State', phone: 'state' },
			{ key: 'action', label: 'Action', phone: 'action' }
		]}
		rows={tokens}
		rowKey={(t) => t.id}
		rowLabel={(t) => t.name}
		empty="No API tokens yet."
	>
		{#snippet phone(t)}
			<Line
				about="token {t.name} (sd_{t.prefix}…)"
				menu={t.revoked ? [] : [{ label: 'Revoke', danger: true, onpick: () => revokeToken(t, tokens.indexOf(t)) }]}
				facts={[`sd_${t.prefix}…`, `${t.scope}${t.can_propose ? ', may ask for changes' : ''}${t.log_projects?.length ? `, may read logs of ${t.log_projects.join(', ')}` : ''}${t.upload_only ? `, only uploads to ${t.upload_service ?? 'a deleted app'}` : ''}`, `expires ${absolute(t.expires_at)}`, `last used ${absolute(t.last_used_at)}`]}
			>
				{#snippet name()}{t.name}{/snippet}
				{#snippet badge()}<span><Mark symbol={tokenState(t).symbol} icon={tokenState(t).icon} /> {tokenState(t).word}</span>{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(t, key)}
			{#if key === 'name'}{t.name}
			{:else if key === 'prefix'}<code>sd_{t.prefix}…</code>
			{:else if key === 'scope'}{t.scope}{t.can_propose ? ', may ask for changes' : ''}{t.log_projects?.length ? `, may read logs of ${t.log_projects.join(', ')}` : ''}{t.upload_only ? `, only uploads to ${t.upload_service ?? 'a deleted app'}` : ''}
			{:else if key === 'expires'}{absolute(t.expires_at)}
			{:else if key === 'used'}{absolute(t.last_used_at)}
			{:else if key === 'state'}<Mark symbol={tokenState(t).symbol} icon={tokenState(t).icon} /> {tokenState(t).word}
			{:else if !t.revoked}
				<button type="button" class="row-action" onclick={() => revokeToken(t, tokens.indexOf(t))}>Revoke<span class="sr"> token {t.name} (sd_{t.prefix}…)</span></button>
			{:else}<span class="muted">None</span>
			{/if}
		{/snippet}
	</ResponsiveTable>
</Card>
</div>

<Dialog bind:this={dlg} title={created ? 'Your new token' : 'Create a token'} onclose={wipe}>
	<Alerts error={dlgError} links={dlgLinks} status={dlgStatus} bind:this={dlgAlerts} />
	{#if created}
		<div role="group" aria-labelledby="new-token-heading">
			<h3 id="new-token-heading" tabindex="-1">Copy it now</h3>
			<p>It is shown only once and cannot be looked up later.</p>
			<div class="codeblock"><code id="new-token">{created.token}</code><button type="button" onclick={copyToken}>Copy token</button></div>
			<p class="hint">{created.scope} access, expires {absolute(created.expires_at)}.</p>
		</div>
		<div class="actions"><button type="button" class="primary" onclick={() => dlg?.close()}>I have copied it</button></div>
	{:else}
		<form onsubmit={createToken} aria-busy={busyToken} novalidate data-hold={busyToken}>
			<Field id="token-name" label="Name" bind:value={tokenName} autocomplete="off" hint="What it is for, for example “backup script”." error={tokenErrors.name} />
			<fieldset>
				<legend>Access</legend>
				<!-- A member's tokens are at most write (plan 0039). -->
				{#each SCOPES.filter(([v]) => v !== 'admin' || isAdmin()) as [v, label, hint] (v)}
					<label class="radio"><input type="radio" name="token-scope" value={v} bind:group={tokenScope} aria-describedby="scope-{v}-h" /> {label}</label>
					<p id="scope-{v}-h" class="hint">{hint}</p>
				{/each}
			</fieldset>
			{#if tokenScope === 'read'}
				<label class="radio"><input type="checkbox" bind:checked={canAsk} aria-describedby="can-ask-h" /> May ask for changes</label>
				<p id="can-ask-h" class="hint">An AI client can then request a deploy, a restart or the deletion of a service. Nothing happens before you approve it on Change requests.</p>
			{/if}
			{#if tokenScope === 'read' && isAdmin()}
				<div>
					<label class="radio"><input type="checkbox" bind:checked={readLogs} onchange={loadProjects} aria-describedby="read-logs-h" /> Let this client read logs</label>
					<p id="read-logs-h" class="hint">An AI client can then read the output, deploy logs and request logs of the apps in the projects you choose.</p>
				</div>
				{#if readLogs}
					<fieldset id="token-log-projects" tabindex="-1" aria-describedby={tokenErrors.projects ? 'token-log-projects-error' : undefined}>
						<legend>Projects whose logs it may read (1 to 20)</legend>
						{#if projectsError}<p>{projectsError}</p>
						{:else if !projects}<p>Loading…</p>
						{:else if !projects.length}<p>There are no projects yet.</p>
						{:else}
							{#each projects as p (p)}
								<label class="project"><input type="checkbox" value={p} bind:group={logProjects} /> {p}</label>
							{/each}
						{/if}
						{#if tokenErrors.projects}<p id="token-log-projects-error" class="error">{tokenErrors.projects}</p>{/if}
					</fieldset>
					<div id="logs-sent" class="sent">
						<p><strong>What leaves this server.</strong> The AI client gets lines from the output of the apps in the projects you choose, their deploy logs and their request logs. It usually sends them to its AI provider, such as Anthropic or OpenAI. ServerDock cannot take them back or see what happens to them there.</p>
						<p><strong>Removed first:</strong> the values you marked as secret in these projects and their usual encodings, common forms of passwords, keys, tokens and cookies, e-mail addresses and IP addresses.</p>
						<p><strong>Not removed:</strong> names, orders, messages and anything else your apps write. An app can also print a secret in a way ServerDock cannot recognise.</p>
						<p>Switch this on only for projects whose logs the AI company may read. If your apps log personal data, check whether you may share it. Do not give the same client a second token that may ask for changes: its requests would not be marked.</p>
					</div>
					<div>
						<label class="radio"><input type="checkbox" id="token-logs-understood" bind:checked={understood} aria-invalid={tokenErrors.understood ? 'true' : undefined} aria-describedby={tokenErrors.understood ? 'logs-sent token-logs-understood-error' : 'logs-sent'} /> I understand what is sent</label>
						{#if tokenErrors.understood}<p id="token-logs-understood-error" class="error">{tokenErrors.understood}</p>{/if}
					</div>
				{/if}
			{/if}
			{#if tokenScope === 'write' && isAdmin()}
				<Field id="token-app" label="Only upload to one app (optional)" bind:value={uploadApp} error={tokenErrors.app} autocomplete="off" hint="As project/service. The token can then only send a folder to that app (serverdock up) and read its builds and deploys. What it sends runs as the app, so its holder can read the app’s variables, volumes and databases." />
			{/if}
			<div class="field">
				<label for="token-expiry">Expires</label>
				<select id="token-expiry" bind:value={preset}>
					<option value="30">In 30 days</option>
					<option value="90">In 90 days</option>
					<option value="180">In 180 days</option>
					<option value="365">In 365 days</option>
					<option value="custom">Custom</option>
				</select>
			</div>
			{#if preset === 'custom'}
				<Field id="token-days" label="Expires in (days)" bind:value={customDays} inputmode="numeric" hint="1 to 365." error={tokenErrors.days} />
			{/if}
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busyToken}>Create token…</button>
				<button type="button" onclick={() => dlg?.close()}>Cancel</button>
			</div>
		</form>
	{/if}
</Dialog>

<style>
	h3:focus {
		outline: none;
	}
	.muted {
		color: var(--muted);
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
	fieldset {
		margin: 0 0 1rem;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
	}
	.radio {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.radio input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.radio + .hint {
		margin-top: 0;
	}
	.project {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		overflow-wrap: anywhere;
	}
	.project input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.sent {
		margin-bottom: 0.5rem;
	}
</style>
