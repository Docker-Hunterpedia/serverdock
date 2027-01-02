<script lang="ts">
	import Badge from '../../../../lib/Badge.svelte';
	import Line from '../../../../lib/Line.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	// Settings > Builds (plan 0007): the limits of the build container, the GitHub App, and the git tokens.
	// Loaded on opening and by "Try again"; nothing polls. A saved token is never shown or returned: Edit keeps it
	// unless Replace is chosen.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import {
		BUILDS_DOCS_URL,
		cpusMilli,
		cpusText,
		getGithubStatus,
		listGitTokens,
		type BuildSettings,
		type GitToken,
		type GithubStatus
	} from '../../../../lib/builds';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { byteLength } from '../../../../lib/env';
	import { intField, loadErrorMessage, notDone } from '../../../../lib/services';
	import { listServers, type ServerRow } from '../../../../lib/servers';
	import { absolute } from '../../../../lib/time';

	let status = $state('');
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let savedFocus = false;
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	async function say(text: string) {
		alert = null;
		links = [];
		status = text;
		await tick();
	}
	async function problem(text: string, ls: { id: string; text: string }[] = []) {
		status = '';
		alert = text;
		links = ls;
		await tick();
		(mode === 'closed' ? alerts : dlgAlerts)?.focus();
	}
	/** A failed action: a 401 goes to the Signed-out screen; anything else is said in the alert. */
	async function fail(e: unknown, what: string) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) {
			await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			return;
		}
		await problem(notDone(what, e));
	}

	// ---- build limits -----------------------------------------------------------
	let image = $state('');
	let limits: BuildSettings | undefined = $state();
	let limitsError: string | null = $state(null);
	let mem = $state('');
	let cpu = $state('');
	let cache = $state('');
	let timeout = $state('');
	let lerrors: Record<string, string> = $state({});
	let lbusy = $state(false);

	/** After a load, was is what the fields were last filled from: what somebody changed since is kept. */
	function fill(s: BuildSettings, was?: BuildSettings) {
		const next = (now: string, old: string | undefined, to: string) => (old === undefined || now === old ? to : now);
		mem = next(mem, was && String(was.memory_mb), String(s.memory_mb));
		cpu = next(cpu, was && cpusText(was.cpus_milli), cpusText(s.cpus_milli));
		cache = next(cache, was && String(was.cache_mb), String(s.cache_mb));
		timeout = next(timeout, was && String(was.timeout_s), String(s.timeout_s));
	}
	async function loadLimits(c: AbortController) {
		try {
			const out = await runAction<BuildsOut>('builds.settings_get', {}, c.signal);
			if (c !== ctrl) return;
			fillBuilders(out);
			image = out.image;
			const was = limits;
			limits = out.settings;
			limitsError = null;
			fill(out.settings, was);
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) limitsError = msg;
		}
	}

	const LIMIT_LABELS: Record<string, string> = { mem: 'Memory', cpu: 'CPU', cache: 'Build cache cap', timeout: 'Longest build' };
	async function saveLimits(e: SubmitEvent) {
		e.preventDefault();
		if (lbusy) return;
		const errs: Record<string, string> = {};
		const m = intField(mem, 256, 16384);
		const c = cpusMilli(cpu);
		const ca = intField(cache, 512, 102400);
		const t = intField(timeout, 300, 7200);
		if (m === undefined || m === 'bad') errs.mem = 'Enter whole megabytes from 256 to 16384.';
		if (c === undefined) errs.cpu = 'Enter CPUs from 0.25 to 16, for example 1 or 0.5.';
		if (ca === undefined || ca === 'bad') errs.cache = 'Enter whole megabytes from 512 to 102400.';
		if (t === undefined || t === 'bad') errs.timeout = 'Enter whole seconds from 300 to 7200.';
		lerrors = errs;
		const keys = Object.keys(errs);
		if (keys.length) {
			await problem(`${keys.length} ${keys.length === 1 ? 'problem' : 'problems'}. Nothing was saved.`, keys.map((k) => ({ id: `b-${k}`, text: `${LIMIT_LABELS[k]}: ${errs[k]}` })));
			return;
		}
		lbusy = true;
		await say('Saving…');
		try {
			const out = await runAction<{ image: string; settings: BuildSettings }>('builds.settings_set', {
				memory_mb: m as number,
				cpus_milli: c as number,
				cache_mb: ca as number,
				concurrency: 1, // fixed: one slot shared with backups, restores and housekeeping
				timeout_s: t as number
			});
			limits = out.settings;
			fill(out.settings);
			await say('Saved. The limits apply to the next build.');
		} catch (err) {
			await fail(err, 'Not saved: ');
		} finally {
			lbusy = false;
		}
	}

	// ---- builder servers (plan 0045) ---------------------------------------------
	type BuildsOut = { image: string; settings: BuildSettings; server_amd64: string; server_arm64: string };
	const ARCHS = ['amd64', 'arm64'] as const;
	type Arch = (typeof ARCHS)[number];
	let servers: ServerRow[] | undefined = $state();
	let serversError: string | null = $state(null);
	let chosen: Record<Arch, string> = $state({ amd64: '', arm64: '' });
	let saved: Record<Arch, string> = $state({ amd64: '', arm64: '' });
	let bbusy = $state(false);
	let refused: Arch | undefined = $state();

	/** A choice that was not saved stays; sent are those a save has just answered for. */
	function fillBuilders(out: BuildsOut, sent: Arch[] = []) {
		const next = { amd64: out.server_amd64, arm64: out.server_arm64 };
		for (const a of ARCHS) if (sent.includes(a) || chosen[a] === saved[a]) chosen[a] = next[a];
		saved = next;
	}
	async function loadServers(c: AbortController) {
		try {
			const out = await listServers(c.signal);
			if (c !== ctrl) return;
			servers = out.servers.filter((s) => s.kind !== 'local');
			serversError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) serversError = msg;
		}
	}
	/** What the server list knows of a choice; the save asks the server itself. */
	function serverWords(s: ServerRow): string {
		const facts = [s.arch ?? 'processor not known', s.builder ? 'builder on' : 'not a builder'];
		if (s.status === 'revoked') facts.push('revoked');
		else if (s.status !== 'connected') facts.push('not connected');
		return `${s.name} (${facts.join(', ')})`;
	}
	function chosenWords(arch: Arch): string {
		const s = servers?.find((x) => x.name === chosen[arch]);
		if (!chosen[arch]) return 'No builder is chosen.';
		return s ? `Chosen: ${serverWords(s)}.` : `Chosen: ${chosen[arch]}, which is not in the server list.`;
	}
	async function saveBuilders(e: SubmitEvent) {
		e.preventDefault();
		if (bbusy) return;
		bbusy = true;
		await say('Saving…');
		try {
			// Only what changed: an unchanged builder that is offline must not stop a change of the other.
			const changed = ARCHS.filter((a) => chosen[a] !== saved[a]);
			const out = await runAction<BuildsOut>('builds.set_builders', Object.fromEntries(changed.map((a) => [`server_${a}`, chosen[a]])));
			refused = undefined;
			fillBuilders(out, changed);
			await say('Saved. The choice applies from the next build.');
		} catch (err) {
			await fail(err, 'Not saved: ');
			const said = err instanceof ApiError ? err.message : '';
			refused = ARCHS.find((a) => chosen[a] !== saved[a] && chosen[a] && said.includes(chosen[a]));
			if (refused) links = [{ id: `b-builder-${refused}`, text: `Builder for ${refused}: ${chosen[refused]}` }];
		} finally {
			bbusy = false;
		}
	}

	// ---- the GitHub App ---------------------------------------------------------
	let github: GithubStatus | undefined = $state();
	let githubError: string | null = $state(null);
	let org = $state('');
	let gbusy = $state(false);

	let completed = false; // github.complete answered: a slower github.status must not undo it
	async function loadGithub(c: AbortController) {
		try {
			const out = await getGithubStatus(c.signal);
			if (c !== ctrl || completed) return;
			github = out;
			githubError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) githubError = msg;
		}
	}
	/** GitHub sends the browser back here with ?code&state once the app was created: finish it once, then clean the address. */
	async function completeFromReturn() {
		const q = new URLSearchParams(location.search);
		const code = q.get('code');
		const state = q.get('state');
		if (!code || !state) return;
		history.replaceState(history.state, '', location.pathname);
		await say('Finishing the GitHub App connection…');
		try {
			github = await runAction<GithubStatus>('github.complete', { code, state });
			completed = true;
			githubError = null;
			await say(`GitHub App ${github.slug ?? ''} connected. Install it on the repositories you want to build.`.replace('  ', ' '));
		} catch (e) {
			await fail(e, 'The GitHub App was not connected: ');
		}
	}
	async function connect(e: SubmitEvent) {
		e.preventDefault();
		if (gbusy) return;
		const o = org.trim();
		if (o && !/^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/.test(o)) {
			await problem('The organization is not a GitHub name. Nothing was started.', [{ id: 'gh-org', text: 'Organization: use the name as it is in its GitHub address.' }]);
			return;
		}
		gbusy = true;
		await say('Preparing the GitHub request…');
		try {
			const out = await runAction<{ post_url: string; manifest: string }>('github.manifest', o ? { organization: o } : {});
			// GitHub takes the manifest as a form post and sends the browser back here with a code.
			const f = document.createElement('form');
			f.method = 'post';
			f.action = out.post_url;
			const i = document.createElement('input');
			i.type = 'hidden';
			i.name = 'manifest';
			i.value = out.manifest;
			f.append(i);
			document.body.append(f);
			await say('Going to GitHub to create the app…');
			f.submit();
		} catch (err) {
			gbusy = false;
			await fail(err, 'Could not start: ');
		}
	}
	async function disconnect() {
		const ok = await confirmDialog?.ask({
			title: 'Disconnect the GitHub App?',
			lines: [
				'ServerDock forgets the app. Services that build through it stop building from pushes and cannot send commit statuses until you connect an app again and save their source.',
				'The app itself stays on GitHub: delete it there if you do not need it.'
			],
			confirm: 'Disconnect',
			danger: true
		});
		if (!ok) {
			await say('Cancelled. The GitHub App stays connected.');
			return;
		}
		try {
			github = await runAction<GithubStatus>('github.disconnect', {});
			await say('GitHub App disconnected.');
		} catch (err) {
			await fail(err, 'Not disconnected: ');
		}
	}

	// ---- git tokens -------------------------------------------------------------
	let tokens: GitToken[] | undefined = $state();
	let tokensError: string | null = $state(null);
	let mode: 'closed' | 'add' | 'edit' = $state('closed');
	let tName = $state('');
	let tHost = $state('');
	let tUser = $state('');
	let tToken = $state('');
	let replace = $state(false);
	let hadToken = $state(false);
	let terrors: Record<string, string> = $state({});
	let tbusy = $state(false);
	let opener: HTMLElement | null = null;

	async function loadTokens(c: AbortController) {
		try {
			const out = await listGitTokens(c.signal);
			if (c !== ctrl) return;
			tokens = out;
			tokensError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) tokensError = msg;
		}
	}
	async function openForm(m: 'add' | 'edit', t?: GitToken) {
		mode = m;
		tName = t?.name ?? '';
		tHost = t?.host ?? '';
		tUser = t?.username ?? '';
		tToken = '';
		replace = false;
		hadToken = t?.has_token ?? false;
		terrors = {};
		alert = null;
		links = [];
		await tick();
		dlg?.open();
	}
	/** The dialog went away (Cancel, Escape or a saved token): the form is wiped, the token with it. */
	async function closeForm() {
		mode = 'closed';
		tToken = '';
		terrors = {};
		alert = null;
		links = [];
		if (savedFocus) {
			savedFocus = false;
			await tick();
			alerts?.focusStatus();
		}
	}
	const TOKEN_LABELS: Record<string, string> = { name: 'Name', host: 'Git host', user: 'User name', token: 'Token' };
	async function saveToken(e: SubmitEvent) {
		e.preventDefault();
		if (tbusy) return;
		const errs: Record<string, string> = {};
		const n = tName.trim();
		const h = tHost.trim();
		const u = tUser.trim();
		if (mode === 'add' && (!n || n.length > 64)) errs.name = 'Enter a name of 1 to 64 characters.';
		if (mode === 'add' && (!h || /[\s/@]/.test(h) || h.includes('://'))) errs.host = 'Enter the host only, for example github.com. No https:// and no path.';
		if (!u) errs.user = 'Enter the user name: x-access-token for GitHub tokens, oauth2 for GitLab personal tokens.';
		const typing = mode === 'add' || replace || !hadToken;
		if (typing && byteLength(tToken) < 8) errs.token = 'The token is at least 8 characters.';
		terrors = errs;
		const keys = Object.keys(errs);
		if (keys.length) {
			await problem(`${keys.length} ${keys.length === 1 ? 'problem' : 'problems'}. Nothing was saved.`, keys.map((k) => ({ id: `t-${k}`, text: `${TOKEN_LABELS[k]}: ${errs[k]}` })));
			return;
		}
		tbusy = true;
		await say('Saving…');
		try {
			const input = typing ? { name: n, host: h, username: u, token: tToken } : { name: n, host: h, username: u, keep_token: true };
			const out = await runAction<GitToken>('git_tokens.set', input);
			tToken = '';
			const was = mode;
			tokens = [...(tokens ?? []).filter((t) => t.name !== out.name), out].sort((a, b) => a.name.localeCompare(b.name));
			savedFocus = was === 'add';
			dlg?.close();
			await say(`${was === 'add' ? 'Added' : 'Saved'} the token ${out.name}. It is sent only to ${out.host}.`);
		} catch (err) {
			await fail(err, 'Not saved: ');
		} finally {
			tbusy = false;
		}
	}
	async function removeToken(t: GitToken) {
		const ok = await confirmDialog?.ask({
			title: `Delete the token ${t.name}?`,
			lines: [t.used_by > 0 ? `${t.used_by} ${t.used_by === 1 ? 'service builds' : 'services build'} with it: the server refuses until they use another way in.` : `ServerDock forgets the token for ${t.host}.`],
			confirm: `Delete ${t.name}`,
			danger: true
		});
		if (!ok) {
			await say(`Cancelled. ${t.name} was not deleted.`);
			return;
		}
		try {
			await runAction('git_tokens.delete', { name: t.name });
			tokens = (tokens ?? []).filter((x) => x.name !== t.name);
			await say(`Deleted the token ${t.name}.`);
			alerts?.focusStatus();
		} catch (err) {
			await fail(err, 'Not deleted: ');
		}
	}

	onMount(() => {
		const c = (ctrl = new AbortController());
		void loadLimits(c);
		void loadServers(c);
		void loadGithub(c);
		void loadTokens(c);
		void completeFromReturn();
	});
	onDestroy(() => ctrl?.abort());
	function retry() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		void loadLimits(c);
		void loadServers(c);
		void loadGithub(c);
		void loadTokens(c);
	}

	const tokenColumns = [
		{ key: 'name', label: 'Name' },
		{ key: 'host', label: 'Host', phone: 'detail' },
		{ key: 'user', label: 'User', phone: 'row' },
		{ key: 'token', label: 'Token', phone: 'row' },
		{ key: 'used', label: 'Used by', phone: 'row' },
		{ key: 'updated', label: 'Updated', phone: 'row' },
		{ key: 'actions', label: 'Actions', phone: 'actions' }
	];
</script>

<SettingsSection section="Builds" />
<p class="note">How ServerDock builds services from git: the limits of the build container, the GitHub App for push-to-deploy, and the tokens for private repositories.</p>

<Alerts error={mode === 'closed' ? alert : null} links={mode === 'closed' ? links : []} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />

{#if limitsError || serversError || githubError || tokensError}
	<p class="note" data-testid="builds-load-error"><span aria-hidden="true">◌</span> Status unknown: some of this page could not be loaded. {limitsError ?? serversError ?? githubError ?? tokensError}</p>
	<p><button type="button" onclick={retry}>Try again</button></p>
{/if}

<div class="duo">
	<Card landmark={false} id="c-limits" title="Build limits" testid="card-limits">
		{#if !limits}
			<p class="note">{limitsError ? 'The limits could not be read.' : 'Loading the limits…'}</p>
		{:else}
			<p class="hint">A build runs in its own container with these caps, so it cannot take the server down. They apply to the next build.</p>
			<dl class="kv wide">
				<dt>Build image</dt>
				<dd><code data-testid="builder-image">{image}</code></dd>
				<dt>Builds at once</dt>
				<dd data-testid="build-concurrency">1 <span class="small">One running slot is shared by builds, backups, restores and housekeeping, so a worker always stays free for deploys. More builds wait in the queue.</span></dd>
			</dl>
			<form novalidate onsubmit={saveLimits} aria-busy={lbusy} class="form two">
				<Field id="b-mem" label="Memory (MB)" bind:value={mem} inputmode="numeric" autocomplete="off" error={lerrors.mem} hint="256 to 16384. The container has no swap: a build that needs more fails." />
				<Field id="b-cpu" label="CPU (CPUs)" bind:value={cpu} inputmode="decimal" autocomplete="off" error={lerrors.cpu} hint="0.25 to 16, for example 1 or 0.5." />
				<Field id="b-cache" label="Build cache cap (MB)" bind:value={cache} inputmode="numeric" autocomplete="off" error={lerrors.cache} hint="512 to 102400. Older cache is removed to stay under it." />
				<Field id="b-timeout" label="Longest build (seconds)" bind:value={timeout} inputmode="numeric" autocomplete="off" error={lerrors.timeout} hint="300 to 7200. A build that takes longer is stopped." />
				<div class="actions"><button type="submit" class="primary" aria-disabled={lbusy ? 'true' : undefined}>{lbusy ? 'Saving…' : 'Save limits'}</button></div>
			</form>
		{/if}
	</Card>

	<Card landmark={false} id="c-builders" title="Builder servers" testid="card-builders">
		{#if !limits || !servers}
			<p class="note">{limitsError || serversError ? 'Status unknown: the builders could not be read.' : 'Loading the builders…'}</p>
		{:else}
			<p class="hint">A build for a server runs on the builder chosen for that server's processor. With none chosen it runs on this server, when this server has that processor, and is refused otherwise. A builder that cannot be used fails the build: it does not run here instead. A folder you send is built on this server.</p>
			<p class="hint">Root on a builder server can read the source, the Git token and all variables of the apps built there, and controls every image it builds. The image travels through this server. A builder has limits of its own: the limits above are this server's, except the longest build.</p>
			<p class="hint">A server becomes a builder on its own console, as root: <code>serverdock-agent builder on</code></p>
			{#if servers.length === 0 && !saved.amd64 && !saved.arm64}
				<p data-testid="builders-empty"><span aria-hidden="true">○</span> No other servers yet: builds run on this server. <a href="/servers">Add a server</a></p>
			{:else}
				<form novalidate onsubmit={saveBuilders} aria-busy={bbusy} data-hold={bbusy} class="form">
					{#each ARCHS as arch (arch)}
						<div class="field">
							<label for="b-builder-{arch}">Builder for {arch}</label>
							<select id="b-builder-{arch}" bind:value={chosen[arch]} aria-describedby="b-builder-{arch}-now" aria-invalid={refused === arch ? 'true' : undefined} onchange={() => (refused = refused === arch ? undefined : refused)}>
								<option value="">None chosen</option>
								{#if saved[arch] && !servers.some((s) => s.name === saved[arch])}<option value={saved[arch]}>{saved[arch]} (not in the server list)</option>{/if}
								{#each servers as s (s.name)}<option value={s.name}>{serverWords(s)}</option>{/each}
							</select>
							<p id="b-builder-{arch}-now" class="hint">{chosenWords(arch)}</p>
							{#if servers.some((s) => s.name === saved[arch] && s.status === 'revoked')}
								<p class="warn"><StatusIcon name="warn" /> {saved[arch]} is revoked: builds for {arch} fail until you choose another builder or none.</p>
							{/if}
						</div>
					{/each}
					<div class="actions"><button type="submit" class="primary" aria-disabled={bbusy ? 'true' : undefined}>{bbusy ? 'Saving…' : 'Save builders'}</button></div>
				</form>
			{/if}
		{/if}
	</Card>

	<Card landmark={false} id="c-github" title="GitHub App" testid="card-github">
		{#if githubError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the GitHub App. {githubError}</p>
		{:else if !github}
			<p class="note">Loading the GitHub App…</p>
		{:else if github.connected}
			<dl class="kv wide" data-testid="github-connected">
				<dt>Status</dt>
				<dd><span aria-hidden="true">●</span> Connected</dd>
				<dt>App</dt>
				<dd>{#if github.html_url}<a href={github.html_url} target="_blank" rel="noopener noreferrer">{github.slug ?? 'The app'} on GitHub (opens GitHub)</a>{:else}{github.slug ?? 'Unknown'}{/if}</dd>
				<dt>Created</dt>
				<dd>{absolute(github.created_at)}</dd>
			</dl>
			{#if github.install_url}<p><a href={github.install_url} target="_blank" rel="noopener noreferrer">Install the app on repositories (opens GitHub)</a></p>{/if}
			<p class="hint">A push to the branch of a service that builds through the app builds and deploys it, and commit statuses go back to GitHub.</p>
			<div class="actions"><button type="button" onclick={disconnect}>Disconnect</button></div>
		{:else}
			<div data-testid="github-empty">
				<p><span aria-hidden="true">○</span> Not connected.</p>
				<p class="hint">Connect a GitHub App so a push builds and deploys by itself. ServerDock asks GitHub to create the app for you; you approve it on GitHub, then install it on the repositories you choose. The panel must be opened on its domain name (HTTPS) for GitHub to reach it.</p>
				<form novalidate onsubmit={connect} aria-busy={gbusy} class="form">
					<Field id="gh-org" label="GitHub organization (optional)" bind:value={org} autocomplete="off" hint="Leave empty to create the app under your own GitHub account." />
					<div class="actions"><button type="submit" class="primary" aria-disabled={gbusy ? 'true' : undefined}>{gbusy ? 'Working…' : 'Connect GitHub'}</button></div>
				</form>
				<p><a href={BUILDS_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about git builds (opens GitHub)</a></p>
			</div>
		{/if}
	</Card>
</div>

<div class="stack">
	<Card landmark={false} id="c-tokens" title="Git tokens" testid="card-tokens">
		{#snippet actions()}
			{#if mode === 'closed'}<button type="button" onclick={(e) => { opener = e.currentTarget; void openForm('add'); }}>Add token</button>{/if}
		{/snippet}
		{#if tokensError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the tokens. {tokensError}</p>
		{:else if !tokens}
			<p class="note">Loading the tokens…</p>
		{:else if tokens.length === 0 && mode === 'closed'}
			<div data-testid="tokens-empty">
				<p>No git tokens yet.</p>
				<p class="hint">Public repositories need none. Add a read-only token to build a private repository. It is sealed with the master key, sent only to its own host, and never shown again.</p>
				<p><a href={BUILDS_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about git tokens (opens GitHub)</a></p>
			</div>
		{:else if tokens.length > 0}
			<ResponsiveTable caption="Stored git tokens" hideCaption columns={tokenColumns} rows={tokens} rowKey={(t: GitToken) => t.name} rowLabel={(t: GitToken) => t.name} empty="No git tokens yet.">
				{#snippet phone(t: GitToken)}
					<Line
						about="for {t.name}"
						menu={[{ label: 'Edit', onpick: () => { opener = document.activeElement as HTMLButtonElement; void openForm('edit', t); } }, { label: 'Delete', danger: true, onpick: () => removeToken(t) }]}
						facts={[t.host, t.username, `used by ${t.used_by} ${t.used_by === 1 ? 'service' : 'services'}`, `updated ${absolute(t.updated_at)}`]}
					>
						{#snippet name()}<code>{t.name}</code>{/snippet}
						{#snippet badge()}{#if t.has_token}<Badge icon="ok" word="Saved" />{:else}<Badge icon="error" word="Lost: save it again" tone="strong" />{/if}{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(t: GitToken, key: string)}
					{#if key === 'name'}<code>{t.name}</code>
					{:else if key === 'host'}<code>{t.host}</code>
					{:else if key === 'user'}{t.username}
					{:else if key === 'token'}<span class="nw">{#if t.has_token}<StatusIcon name="ok" />{:else}<StatusIcon name="error" />{/if} {t.has_token ? 'Saved' : 'Lost: save it again'}</span>
					{:else if key === 'used'}{t.used_by} {t.used_by === 1 ? 'service' : 'services'}
					{:else if key === 'updated'}{absolute(t.updated_at)}
					{:else if key === 'actions'}
						<button type="button" onclick={(e) => { opener = e.currentTarget; void openForm('edit', t); }}>Edit<span class="sr"> {t.name}</span></button>
						<button type="button" onclick={() => removeToken(t)}>Delete<span class="sr"> {t.name}</span></button>
					{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}

	</Card>
</div>

<Dialog bind:this={dlg} title={mode === 'add' ? 'Add a git token' : `Edit ${tName}`} onclose={closeForm}>
	<Alerts error={alert} {links} bind:this={dlgAlerts} />
	<form novalidate onsubmit={saveToken} aria-busy={tbusy} class="form">
					<Field id="t-name" label="Name" bind:value={tName} autocomplete="off" readonly={mode === 'edit'} error={terrors.name} hint={mode === 'edit' ? 'The name cannot be changed. Delete the token and add a new one to use another name.' : 'A label of your choice, 1 to 64 characters. A service picks the token by this name.'} />
					<Field id="t-host" label="Git host" bind:value={tHost} autocomplete="off" error={terrors.host} hint="The only host the token is sent to, with its port when not 443: github.com or gitlab.example.com:8443. No https:// and no path." />
					<Field id="t-user" label="User name" bind:value={tUser} autocomplete="off" error={terrors.user} hint="x-access-token for GitHub tokens, oauth2 for GitLab personal tokens, or the deploy token's user name." />
					{#if mode === 'edit' && hadToken}
						<label class="chk"><input type="checkbox" id="t-replace" bind:checked={replace} aria-describedby="t-replace-h" /> Replace the saved token</label>
						<p id="t-replace-h" class="hint">{replace ? 'The token you type below replaces the saved one.' : 'Unticked: the saved token stays as it is and only the user name can change.'}</p>
					{/if}
					{#if mode === 'add' || replace || !hadToken}
						<Field id="t-token" label={mode === 'edit' ? 'New token' : 'Token'} bind:value={tToken} type="password" autocomplete="new-password" error={terrors.token} hint="The repository's Dockerfile can read this token: use a read-only token limited to the repositories you build. It is sealed with the master key and never shown again." />
					{/if}
					<div class="actions">
						<button type="submit" class="primary" aria-disabled={tbusy ? 'true' : undefined}>{tbusy ? 'Saving…' : mode === 'add' ? 'Add token' : 'Save changes'}</button>
						<button type="button" onclick={() => dlg?.close()}>Cancel</button>
					</div>
				</form>
</Dialog>

<style>
	.two {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 12rem), 1fr));
		gap: 0 1.5rem;
		align-items: start;
	}
	.two > .actions {
		grid-column: 1 / -1;
	}
	.form {
		max-width: 36rem;
		margin-top: 0.75rem;
	}
	.chk {
		display: flex;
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
</style>
