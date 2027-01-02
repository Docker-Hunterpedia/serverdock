<script lang="ts">
	import Line from '../../../lib/Line.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import Mark from '../../../lib/Mark.svelte';
	// ShieldDock (plan 0015 P1-4): the host checks and the panel IP allowlist. The page loads on
	// navigation and by Refresh only: no polling and no timer. A new list is on trial for five
	// minutes on the server; the page says until when and offers to keep it.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Icon, { type NavIcon } from '../../../lib/Icon.svelte';
	import ShieldTabs from '../../../lib/ShieldTabs.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import { diskFix, hostFix } from '../../../lib/fixes';
	import { hostStatus, type HostStatus } from '../../../lib/hostupdates';
	import { ApiError, changedSince, signedOutReason } from '../../../lib/api';
	import { SEC6_DOCS_URL, DOCKER_N13_URL, getChecks, getDocker, getExposure, mutationMessage, withCommands as serverCommands, type DockerInfo, type Exposure, type SystemChecks } from '../../../lib/services';
	import { checkState as serverState } from '../../../lib/labels';
	import { me } from '../../../lib/me.svelte';
	import { securityStatus, vulnLine, type SecurityStatus } from '../../../lib/security';
	import {
		DOCS,
		checkAccess,
		checkState,
		clock,
		confirmAccess,
		disableAccess,
		entriesText,
		getAccess,
		getShield,
		parseEntries,
		safeDocs,
		secondsLeft,
		setAccess,
		setHooksStrict,
		sourceText,
		stateLines,
		withCommands,
		GUIDE_TEXT,
		type AccessEntry,
		type AccessGet,
		type Warning,
		type ShieldStatus
	} from '../../../lib/shield';

	let shield: ShieldStatus | undefined = $state();
	let access: AccessGet | undefined = $state();
	let checks: SystemChecks | undefined = $state();
	let exposure: Exposure | undefined = $state();
	let docker: DockerInfo | undefined = $state();
	let checksFailed = $state(false);
	/** Undefined when it could not be read. */
	let host: HostStatus | undefined = $state();
	/** Undefined when it could not be read, or for a member. */
	let security: SecurityStatus | undefined = $state();
	let securityAsked = $state(false);
	const soon = $derived(security?.end_of_support.filter((t) => t.state === 'ending' || t.state === 'ended').length ?? 0);
	let exposureFailed = $state(false);
	let exposureOpen = $state(false);
	let loadFailed = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let editing = $state(false);
	let text = $state('');
	let fieldError = $state('');
	let warnings: Warning[] = $state([]);
	let ack = $state(false);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	onMount(() => {
		void load(false);
	});
	onDestroy(() => {
		ctrl?.abort();
	});

	async function say(t: string) {
		error = null;
		links = [];
		status = '';
		await tick();
		status = t;
	}
	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function fail(e: unknown) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await stop(mutationMessage(e));
	}

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			// The server checks are a courtesy read: a failure marks only their own part (as on the Projects page before).
			const soft = <T,>(p: Promise<T>) =>
				p.then(
					(x) => ({ ok: true as const, x }),
					(e) => {
						if (e instanceof DOMException && e.name === 'AbortError') throw e;
						return { ok: false as const, x: undefined };
					}
				);
			const [s, a, chk, exp, dock, hu] = await Promise.all([getShield(c.signal), getAccess(c.signal), soft(getChecks(c.signal)), soft(getExposure(c.signal)), soft(getDocker(c.signal)), soft(hostStatus(c.signal))]);
			if (c !== ctrl) return;
			shield = s;
			access = a;
			checks = chk.x;
			checksFailed = !chk.ok;
			exposure = exp.x;
			exposureFailed = !exp.ok;
			docker = dock.x;
			host = hu.x;
			// Last, and not waited for: it asks Docker about every image, and the cards above
			// are needed most when Docker does not answer.
			if (me.role !== 'member')
				void soft(securityStatus(c.signal)).then(
					(r) => {
						if (c !== ctrl) return;
						security = r.x;
						securityAsked = true;
					},
					() => {} // aborted by the next load
				);
			void openAnchor();
			loadFailed = false;
			if (announce) await say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			loadFailed = true;
			await stop('Could not load ShieldDock. ' + (e instanceof ApiError ? mutationMessage(e) : ''));
		}
	}

	/** /shield#exposure-row opens the details; any #check-<id> or #exposure-row scrolls to its row (the page builds after its data arrives). */
	async function openAnchor() {
		await tick();
		const id = location.hash.slice(1);
		if (id === 'exposure-row') exposureOpen = true;
		if (id.startsWith('check-') || id === 'exposure-row') {
			await tick();
			document.getElementById(id)?.scrollIntoView({ block: 'center' });
		}
	}
	const exposed = $derived(exposure?.containers.length ?? 0);
	const shownContainers = $derived((exposure?.containers ?? []).slice(0, 10));
	const portText = (c: { ports: { host_port: number; proto: string }[]; ports_truncated?: boolean }) =>
		[...new Set(c.ports.map((p) => `${p.host_port}/${p.proto}`))].join(', ') + (c.ports_truncated ? ', …' : '');
	const pending = $derived(!!access && access.pending.length > 0);
	const enabled = $derived(!!access && access.active.length > 0);
	const minutesLeft = $derived(Math.ceil(secondsLeft(access?.deadline) / 60));

	function startEdit() {
		text = entriesText(access?.active.length ? access.active : []);
		if (!text && access?.your_address && !access.loopback) text = `${access.your_address} my address`;
		fieldError = '';
		warnings = [];
		editing = true;
		void tick().then(() => document.getElementById('allow-list')?.focus());
	}
	function addMine() {
		if (!access?.your_address) return;
		const line = `${access.your_address} my address`;
		text = text.trim() ? `${text.trim()}\n${line}` : line;
		warnings = [];
		void say(`Added your address, ${access.your_address}.`);
	}

	/** Shows what the proposed list would do to other people before anything is saved; focus goes to the list. */
	async function warn(w: Warning[]) {
		warnings = w;
		ack = false;
		await tick();
		document.getElementById('warn-h')?.focus();
	}

	async function save() {
		if (busy) return;
		if (warnings.length && !ack) return stop('Tick "I understand" first.');
		const parsed = parseEntries(text);
		if (parsed.error) {
			fieldError = parsed.error;
			return stop(parsed.error, [{ id: 'allow-list', text: 'Allowed addresses' }]);
		}
		fieldError = '';
		busy = true;
		const checked = text;
		try {
			if (!warnings.length) {
				const c = await checkAccess(parsed.entries);
				if (text !== checked) return await stop('The list changed while it was checked. Nothing was saved: save again.');
				if (c.warnings.length) return await warn(c.warnings);
			}
			const out = await setAccess(parsed.entries, warnings.length > 0 && ack);
			editing = false;
			warnings = [];
			await load(false);
			await say(`The new list is on trial until ${clock(out.deadline)}. Keep it before then, from an address on the list, or the previous list comes back by itself.`);
			await tick();
			document.getElementById('keep')?.focus();
		} catch (e) {
			// The warnings changed since the check: nothing was saved; the next Save checks again.
			if (e instanceof ApiError && e.code === 'needs_ack') {
				warnings = [];
				ack = false;
				return stop('The warnings changed. Nothing was saved: save again.');
			}
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function keep() {
		if (busy) return;
		if (!access?.allowed_pending) return stop('Keep the new list from an address on it: that proves the list lets you in.');
		busy = true;
		try {
			const seen = access.pending.map((e) => e.cidr);
			const out = await confirmAccess(seen);
			await load(false);
			await say(`Kept. ${out.active.length} ${out.active.length === 1 ? 'address range' : 'address ranges'} may reach the panel.`);
			await tick();
			document.getElementById('access-title')?.focus();
		} catch (e) {
			// Another list is on trial now: it is read, and Keep is pressed again for what is shown.
			if (changedSince(e)) await load(false);
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function turnOff() {
		if (busy) return;
		busy = true;
		try {
			await disableAccess();
			editing = false;
			await load(false);
			await say('The allowlist is off: any address can reach the sign-in page.');
			await tick();
			document.getElementById('access-title')?.focus();
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function toggleHooks() {
		if (busy || !access) return;
		const strict = !access.hooks_strict;
		busy = true;
		try {
			const out = await setHooksStrict(strict);
			await load(false);
			await say(out.hooks_strict ? 'On: webhooks must also come from an address on the allowlist.' : 'Off: signed webhooks are accepted from any address.');
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	type Layer = { id: string; icon: NavIcon; title: string; text: string; on: boolean; warn: boolean; state: string };
	const own = $derived((checks?.checks ?? []).map((c) => ({ ...c, own: true as const })));
	const bad = (state: string) => state !== 'ok';
	/** What needs you comes first; the order is otherwise the server's. */
	const hostRows = $derived([...(shield?.checks ?? [])].sort((a, b) => Number(bad(b.state)) - Number(bad(a.state))));
	const ownRows = $derived([...own].sort((a, b) => Number(bad(b.state)) - Number(bad(a.state))));
	const wrong = $derived([...(shield?.checks ?? []), ...own].filter((c) => c.state === 'warning' || c.state === 'problem').length + (exposed > 0 ? 1 : 0));
	const unread = $derived([...(shield?.checks ?? []), ...own].filter((c) => !['ok', 'warning', 'problem'].includes(c.state)).length + (checksFailed || exposureFailed ? 1 : 0));
	const APPS: Record<string, string> = { not_available: 'Not available on this server yet', off: 'Off: no app is protected', on: 'On, confirmed by the servers' };
	const layers = $derived.by((): Layer[] => {
		if (!shield || !access) return [];
		const app = shield.app_protection;
		return [
			{ id: 'apps', icon: 'globe', title: 'Your apps', text: 'Refuses scanners, floods of requests and addresses you do not want, before they reach an app. You turn it on for each app.', on: app === 'on', warn: !Object.hasOwn(APPS, app), state: APPS[app] ?? 'Some protection is not enforced' },
			{ id: 'panel', icon: 'lock', title: 'This panel', text: 'Lets only the addresses on your list open the sign-in page. Everybody else gets no answer from it.', on: enabled && !pending, warn: pending || access.unreadable, state: access.unreadable ? 'The list could not be read' : pending ? `On trial until ${clock(access.deadline ?? '')}` : enabled ? `On: ${access.active.length} ${access.active.length === 1 ? 'address range' : 'address ranges'} allowed` : 'Off: any address can open it' },
			{ id: 'host', icon: 'servers', title: 'This server', text: 'Looks at SSH, system updates, open ports and the firewall, and tells you what to fix. It is always on and changes nothing.', on: !wrong && !unread, warn: wrong > 0, state: wrong ? `${wrong} ${wrong === 1 ? 'check needs' : 'checks need'} attention` : unread ? `${unread} could not be read` : 'All checks are OK' }
		];
	});
	const notes = $derived(shield ? stateLines(shield).filter((l) => !/^(On|Off|Unreadable|App protection)\b/.test(l.text)) : []);
	async function setUp() {
		startEdit();
		await tick();
		document.getElementById('access-title')?.scrollIntoView({ block: 'start' });
	}

	const columns = [
		{ key: 'cidr', label: 'Address range' },
		{ key: 'label', label: 'Label', phone: 'detail' },
		{ key: 'added', label: 'Added', phone: 'row' }
	];
</script>

<svelte:head>
	<title>ShieldDock · ServerDock</title>
</svelte:head>


<div class="head">
	<div>
		<PageHeading>ShieldDock</PageHeading>
		<p class="sub">Protects your apps, this panel and this server. Each part works on its own.</p>
	</div>
	<div class="actions">
		<RefreshButton onclick={() => load(true)} />
	</div>
</div>

<ShieldTabs />
<Alerts {error} {links} {status} bind:this={alerts} />

{#snippet cmdText(t: string, split: typeof withCommands)}{#each split(t) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}{/snippet}

{#if loadFailed && !shield}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load ShieldDock. Use Refresh to try again.</p>
{:else if !shield || !access}
	<p class="note">Loading ShieldDock…</p>
{:else}
	<ul class="layers" role="list" data-testid="shield-state">
		{#each layers as l (l.id)}
			<li data-layer={l.id}>
				<h2><span class="ico"><Icon name={l.icon} /></span>{l.title}</h2>
				<p class="now">{#if l.warn}<StatusIcon name="warn" />{:else if l.on}<StatusIcon name="ok" />{:else}<span aria-hidden="true">○</span>{/if} {l.state}</p>
				<p class="what">{l.text}</p>
				<div class="do">
					{#if l.id === 'apps'}
						<a class={l.on || l.warn ? 'button' : 'primary'} href="/shield/apps">{l.on || l.warn ? 'Manage protected apps' : 'Protect an app'}</a>
						{#if l.on || l.warn}<a class="button" href="/shield/bans">Open bans</a>{/if}
					{:else if l.id === 'panel'}
						{#if pending}<a class="primary" href="#access">Keep or undo it</a>
						{:else if access.behind_cdn || access.unreadable}<a class="button" href="#access">See why</a>
						{:else}<button type="button" onclick={setUp}>{enabled ? 'Change the list' : 'Set up an allowlist'}</button>{/if}
					{:else}
						<a class="button" href="#host">{wrong ? 'See what to fix' : 'See the checks'}</a>
					{/if}
				</div>
			</li>
		{/each}
	</ul>
	{#if notes.length}
		<ul class="notes" role="list">{#each notes as l, i (i)}<li><Mark symbol={l.symbol} icon={l.icon} /> {l.text}</li>{/each}</ul>
	{/if}

	{#snippet check(title: string, detail: string, state: string, split: typeof withCommands)}
		{const w = $derived(checkState(state))}
		{#if state === 'ok'}<StatusIcon name="ok" />{:else}<Mark symbol={w.symbol} icon={w.icon} />{/if}
		<span>{title}<span class="small">{@render cmdText(detail, split)}</span></span>
	{/snippet}

	<div class="duo">
		{#if me.role !== 'member'}
			<Card id="lists" title="Known problems" testid="security-lists" wide>
				{#if !security}
					<p class="note">{securityAsked ? '◌ Unknown: could not be read.' : 'Loading…'}</p>
				{:else}
					<ul>
						<li><a href="/shield/vulnerabilities">Vulnerabilities</a>: {vulnLine(security.vulnerabilities)}</li>
						<li><a href="/shield/end-of-support">End of support</a>: {soon ? `${soon} ended or ending within 90 days.` : 'nothing ended or ending within 90 days among what is known.'}</li>
					</ul>
				{/if}
			</Card>
		{/if}
		<Card id="host" title="Server checks" testid="host-checks">
			<ul class="rows" role="list">
				{#each hostRows as c (c.id)}
					{const fix = $derived(hostFix(c, host))}
					<li data-shield-check={c.id} data-state={c.state}>
						{@render check(c.title, c.detail, c.state, withCommands)}
						<span class="st">{checkState(c.state).word}</span>
						{#if c.source === 'doctor' || bad(c.state)}
							<div class="fix">
								{#if fix?.note}<span class="small" data-testid="fix-note">{@render cmdText(fix.note, withCommands)}</span>{/if}
								{#if c.source === 'doctor'}<span class="small">{sourceText(c)}.</span>{/if}
								{#if bad(c.state)}
									{#if fix?.button}<a class="button line-button" href={fix.button.href}>{fix.button.label}</a>{/if}
									{#if safeDocs(c.guide)}<a class={fix ? 'guide' : 'button line-button'} href={safeDocs(c.guide)} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}<span class="sr">: {c.title}</span></a>
									{:else if safeDocs(c.docs) && !fix}<a class="button line-button" href={safeDocs(c.docs)} target="_blank" rel="noopener noreferrer"><span>How to fix it<span class="sr">: {c.title}</span> (opens GitHub)</span></a>{/if}
								{/if}
							</div>
						{/if}
					</li>
				{/each}
			</ul>
			<h3 id="server-checks-title">ServerDock itself</h3>
			<div data-testid="checks-card" role="group" aria-labelledby="server-checks-title">
				{#if checksFailed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the server checks. Use Refresh to try again.</p>{/if}
				<ul class="rows" role="list">
					{#each ownRows as c (c.id)}
						{const fix = $derived(diskFix(c))}
						<li id="check-{c.id}" data-check={c.id}>
							{@render check(c.title, c.detail, c.state, serverCommands)}
							<span class="st">{serverState(c.state).word}</span>
							{#if fix?.button}
								<div class="fix"><a class="button" href={fix.button.href}>{fix.button.label}<span class="sr">{fix.button.sr}</span></a></div>
							{/if}
						</li>
					{/each}
					{#if exposed > 0}
						<li id="exposure-row" data-testid="exposure-row">
							<StatusIcon name="warn" />
							<span>Other containers publish ports<span class="small">{exposed} {exposed === 1 ? 'container' : 'containers'} outside ServerDock</span></span>
							<span class="st">Warning</span>
							<details bind:open={exposureOpen}>
								<summary>What it means that other containers publish ports</summary>
								<p>
									{exposed}
									{exposed === 1 ? 'container publishes a port' : 'containers publish ports'} on this server's address:
									{#each shownContainers as c, i (c.name)}{i > 0 ? ', ' : ''}{c.name} ({portText(c)}){/each}{#if exposed > shownContainers.length || exposure?.truncated}, and more{/if}.
									A service there that uses HTTPS could receive your panel sign-in cookie.
								</p>
								<p class="acts"><a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></p>
							</details>
						</li>
					{:else if exposureFailed}
						<li id="exposure-row" data-testid="exposure-row">
							<span aria-hidden="true">◌</span>
							<span>Other containers publish ports<span class="small">Could not check which other containers publish ports on this server.</span></span>
							<span class="st">Unknown</span>
						</li>
					{:else if exposure}
						<li id="exposure-row" data-testid="exposure-row">
							<StatusIcon name="ok" />
							<span>Other containers publish ports<span class="small">No other container publishes a port on this server's address.</span></span>
							<span class="st">OK</span>
						</li>
					{/if}
				</ul>
				{#if docker?.engine}
					{#if docker.binds_enabled && docker.bind_warnings?.length}
						<div class="unknown-note" data-testid="bind-warnings">
							<p><StatusIcon name="warn" /> Bind mounts are on, and ServerDock's start found something to fix about the bind roots:</p>
							<ul>{#each docker.bind_warnings as w, i (i)}<li>{w}</li>{/each}</ul>
						</div>
					{/if}
					{#if docker.pre_28}
						<p class="unknown-note" data-testid="pre28">
							<StatusIcon name="warn" /> This Docker engine is older than 28.0. On engines before 28.0 with iptables, other machines on your network may be able to reach container ports that are not published. ServerDock has not checked your firewall. Docker 28 and later close this by default.
							<span class="acts"><a href={DOCKER_N13_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></span>
						</p>
					{:else if docker.version_unrecognised}
						<p class="small"><span aria-hidden="true">◌</span> ServerDock does not recognise this version string, so it says nothing about it.</p>
					{/if}
				{/if}
			</div>
			<p class="small more">Some checks need root: run <code>sudo serverdock doctor</code> on the server, then use Refresh. <a href="{DOCS}#host-checks" target="_blank" rel="noopener noreferrer">What each check means (opens GitHub)</a></p>
		</Card>

		<Card id="access" title="Who can open this panel" testid="panel-access">
			{#if access.unreadable}
				<p class="warn"><span aria-hidden="true">✕</span> <strong>Problem:</strong> the stored allowlist could not be read, so only an SSH tunnel reaches the panel. Reset it on the server with the command below.</p>
			{/if}
			<dl class="kv wide">
				<dt>State</dt>
				<dd data-testid="access-state">{pending ? 'On trial' : enabled ? 'On' : 'Off'}: {pending ? `a new list is in force until ${clock(access.deadline ?? '')}` : enabled ? `${access.active.length} ${access.active.length === 1 ? 'address range' : 'address ranges'} may reach the panel` : 'any address can reach the sign-in page'}.</dd>
				<dt>Your address</dt>
				<dd data-testid="your-address">
					{#if access.your_address}{access.your_address}{:else}<span aria-hidden="true">◌</span> unknown{/if}
					<span class="small">
						{#if access.loopback}You are on loopback (an SSH tunnel), which the list never blocks.
						{:else if access.behind_cdn}This request came through Cloudflare, so ServerDock sees Cloudflare's address, not yours. Reach the panel directly or through an SSH tunnel to set a list.
						{:else if pending}{access.allowed_pending ? 'The new list allows it.' : 'The new list does not allow it.'}
						{:else if enabled}{access.allowed_now ? 'The list allows it.' : 'The list does not allow it.'}{/if}
					</span>
				</dd>
			</dl>

			{#if !enabled && !pending && !editing}
				<ol class="steps">
					<li>Write down the addresses that may open the panel, such as your office.</li>
					<li>The list is on trial for {Math.round(access.window_seconds / 60)} minutes.</li>
					<li>Press <b>Keep the new list</b>. If you do not, it undoes itself, so you cannot lock yourself out.</li>
				</ol>
			{/if}
			{#if pending}
				<div class="trial" data-testid="trial">
					<p>
						<strong>On trial until {clock(access.deadline ?? '')}</strong> ({#if minutesLeft <= 0}less than a minute, or already ended; use Refresh{:else}about {minutesLeft} {minutesLeft === 1 ? 'minute' : 'minutes'} left when this page loaded{/if}). If nobody keeps it from an address on the list before then, the previous list comes back by itself, even if this page is closed.
					</p>
					<ul class="plain" role="list">
						{#each access.pending as e (e.cidr)}<li><code>{e.cidr}</code>{e.label ? ` ${e.label}` : ''}</li>{/each}
					</ul>
					<p class="acts"><button type="button" id="keep" class="primary" onclick={keep} aria-disabled={busy || !access.allowed_pending ? 'true' : undefined} aria-describedby={!access.allowed_pending ? 'keep-why' : undefined}>Keep the new list</button></p>
					{#if !access.allowed_pending}<p class="small" id="keep-why">Keep it from an address on the new list: that proves the list lets you in.</p>{/if}
				</div>
			{/if}

			{#if enabled && !editing}
				<ResponsiveTable caption="Allowed address ranges" hideCaption {columns} rows={access.active} rowKey={(r: AccessEntry) => r.cidr} rowLabel={(r: AccessEntry) => r.cidr} empty="No address ranges.">
					{#snippet phone(r: AccessEntry)}
						<Line facts={[r.label, `added ${clock(r.created_at)}`]}>
							{#snippet name()}<code>{r.cidr}</code>{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(r: AccessEntry, key: string)}
						{#if key === 'cidr'}<code>{r.cidr}</code>{:else if key === 'label'}{r.label || '—'}{:else}{clock(r.created_at)}{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}

			{#if editing}
				<div class="field">
					<label for="allow-list">Allowed addresses</label>
					<p id="allow-list-hint" class="hint">One per line: an IPv4 or IPv6 address or a range such as 203.0.113.0/24, then an optional label. At most {access.max_entries}. Your own address must be on the list.</p>
					<textarea
						id="allow-list"
						rows="5"
						bind:value={text}
						oninput={() => ((warnings = []), (ack = false))}
						autocomplete="off"
						autocapitalize="none"
						spellcheck="false"
						aria-describedby={fieldError ? 'allow-list-hint allow-list-error' : 'allow-list-hint'}
						aria-invalid={fieldError ? 'true' : undefined}
					></textarea>
					{#if fieldError}<p id="allow-list-error" class="error">{fieldError}</p>{/if}
				</div>
				<div data-testid="warnings">
					{#if warnings.length}
						<div class="trial">
							<h3 id="warn-h" tabindex="-1">This list could lock people out. Nothing is saved yet.</h3>
							<ul class="plain" role="list">{#each warnings as w (w.code)}<li><StatusIcon name="warn" /> {w.text}</li>{/each}</ul>
							<label class="chk"><input type="checkbox" id="warn-ack" bind:checked={ack} /> I understand</label>
						</div>
					{/if}
				</div>
				<p class="acts">
					<button type="button" class="primary" onclick={save} aria-disabled={busy || (warnings.length && !ack) ? 'true' : undefined} aria-describedby={warnings.length ? 'warn-h' : undefined}>{warnings.length ? 'Save anyway' : `Put on trial for ${Math.round(access.window_seconds / 60)} minutes`}</button>
					{#if access.your_address && !access.loopback && !access.behind_cdn}<button type="button" onclick={addMine}>Add my address</button>{/if}
					<button type="button" onclick={() => ((editing = false), (warnings = []))}>Cancel</button>
				</p>
			{:else if !access.behind_cdn && !access.unreadable}
				<p class="acts">
					<button type="button" onclick={startEdit}>{enabled ? 'Change the list' : 'Set up an allowlist'}</button>
					{#if enabled || pending}<button type="button" onclick={turnOff} aria-disabled={busy ? 'true' : undefined}>Turn off</button>{/if}
				</p>
			{/if}

			<div class="more-group">
				<details class="more">
					<summary>Webhooks: {access.hooks_strict ? 'must pass the list too' : 'accepted from any address'}</summary>
					<p id="hooks-hint">Signed webhooks (GitHub, generic) are accepted from any address because their signature is checked. You can require the list for them too.{#if !enabled && !pending}{' '}It has no effect while the list is off.{/if}</p>
					<p>Webhooks must also pass the list: <strong data-testid="hooks-strict">{access.hooks_strict ? 'On' : 'Off'}</strong></p>
					<p class="acts"><button type="button" onclick={toggleHooks} aria-disabled={busy ? 'true' : undefined} aria-describedby="hooks-hint" data-testid="hooks-toggle">{access.hooks_strict ? 'Turn off for webhooks' : 'Turn on for webhooks'}</button></p>
				</details>
				<details class="more">
					<summary>Locked out? Reset the list from the server</summary>
					<p>Over SSH on the server, run <code data-testid="reset-command">{access.reset_command || 'sudo serverdock access reset'}</code>.</p>
					<p class="small">Apps keep running: the server does not need stopping. An SSH tunnel to the panel (loopback) is never blocked either.</p>
				</details>
			</div>
			<p class="small more-link"><a href={DOCS + '#panel-ip-allowlist'} target="_blank" rel="noopener noreferrer">Read about the panel IP allowlist (opens GitHub)</a></p>
		</Card>
	</div>
{/if}

<style>
	.layers {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 17rem), 1fr));
		gap: 1rem;
		margin: 0 0 1.125rem;
		padding: 0;
		list-style: none;
	}
	.layers li {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
		padding: 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.layers h2 {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		margin: 0;
	}
	.ico {
		display: grid;
		place-items: center;
		width: 2.25rem;
		height: 2.25rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
	}
	.layers p {
		margin: 0;
	}
	.now {
		display: flex;
		align-items: baseline;
		gap: 0.5rem;
		font-weight: 600;
	}
	.now :global(svg) {
		align-self: center;
	}
	.what {
		color: var(--muted);
	}
	.do {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: auto;
		padding-top: 0.25rem;
	}
	.notes {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		list-style: none;
	}
	.fix {
		grid-column: 2 / -1;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		margin-top: 0.5rem;
	}
	.fix .small {
		flex-basis: 100%;
	}
	.guide {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.steps {
		display: grid;
		gap: 0.375rem;
		margin: 0.75rem 0 1rem;
		padding-left: 1.25rem;
		color: var(--muted);
	}
	.more-group {
		display: grid;
		gap: 0.5rem;
		margin-top: 1.125rem;
	}
	.more-group details {
		margin: 0;
	}
	.more-link {
		margin: 0.75rem 0 0;
	}
	.more {
		margin: 0.75rem 0 0;
	}
	.warn {
		margin: 0 0 0.75rem;
	}
	h3 {
		margin: 1.25rem 0 0.5rem;
		font-size: 1rem;
	}
	.trial {
		border: 2px solid var(--text);
		border-radius: 0.5625rem;
		padding: 0.75rem 1rem;
		margin: 1rem 0;
	}
	.trial p {
		margin: 0 0 0.5rem;
	}
	.plain {
		list-style: none;
		margin: 0 0 0.5rem;
		padding: 0;
	}
	.trial h3 {
		margin-top: 0;
	}
	.plain li {
		margin: 0.25rem 0;
	}
	h3:focus {
		outline: none;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	textarea {
		display: block;
		width: 100%;
		min-height: calc(var(--target) * 2);
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		font-size: 0.9375rem;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
	}
	textarea[aria-invalid='true'] {
		border: 2px solid var(--red);
	}
	[data-testid='reset-command'] {
		word-break: normal;
		overflow-wrap: anywhere;
	}
	.kv {
		margin-bottom: 0.5rem;
	}
	@media (max-width: 56.24rem) {
		.rows > li,
		.rows > li:first-child,
		.rows > li:last-child {
			align-items: start;
			padding: 1rem 0;
			line-height: 1.4;
		}
		.rows .fix {
			gap: 0.75rem;
			margin-top: 0.75rem;
		}
	}
</style>
