<script lang="ts">
	import Line from '../../../lib/Line.svelte';
	import { screen } from '../../../lib/screen.svelte';
	import { reveal } from '../../../lib/reveal';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	import { isAdmin } from '../../../lib/me.svelte';
	import { serverPath, statusMark } from '../../../lib/servers';
	import Mark from '../../../lib/Mark.svelte';
	import { afterNavigate } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import { projectPath } from '../../../lib/nav';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import DomainState from '../../../lib/DomainState.svelte';
	import { splitHeading } from '../../../lib/domains';
	import Icon from '../../../lib/Icon.svelte';
	import StateBadge from '../../../lib/StateBadge.svelte';
	import Badge from '../../../lib/Badge.svelte';
	import PowerDialog from '../../../lib/PowerDialog.svelte';
	import { powerEntries, type PowerService } from '../../../lib/power';
	import ViewToggle from '../../../lib/ViewToggle.svelte';
	import RestoreHold from '../../../lib/RestoreHold.svelte';
	import { takeListNotice } from '../../../lib/flow.svelte';
	import { absolute, relative } from '../../../lib/time';
	import { COLLAPSED_KEY, matchesFilter, matchesQuery, environmentOrder, projectPills, readCollapsed, showingText, writeCollapsed, type Filter } from '../../../lib/serviceslist';
	import { runAction } from '../../../lib/api';
	import { builtHere } from '../../../lib/versions';
	import { DOCS_URL, appAddress, attentionOf, deployPath, deployStatusInfo, listServices, loadErrorMessage, servicePath, type DeleteResult, type Service } from '../../../lib/services';

	// Loaded on navigation and by Refresh; nothing else: no polling and no timers.
	let services: Service[] | undefined = $state();
	// When the list was loaded: relative times are measured from it and never tick (they change on Refresh only).
	let loadedAt = $state(Date.now());
	let error: string | null = $state(null);
	// A message left by the page that sent us here (a queued delete): shown once, in the status region.
	const { message: notice, job: deleteJob, ref: deletedRef } = takeListNotice();
	// What a queued delete did, read from services.delete_result (the service's own rows are gone by then). Asked on load and on Refresh only.
	let deleteState: 'unknown' | 'pending' | 'done' = $state(deleteJob ? 'pending' : 'unknown');
	let deleteLines: string[] = $state([]);
	let deleteLead = $state('');
	async function checkDelete(signal: AbortSignal) {
		if (!deleteJob || deleteState === 'done') return;
		try {
			const r = await runAction<DeleteResult>('services.delete_result', { job: deleteJob }, signal);
			if (r.state === 'succeeded') {
				deleteLead = `Deleted ${deletedRef ?? r.service}.`;
				deleteLines = r.volumes ?? [];
				deleteState = 'done';
				// Said in the status region (and the result stays on the page below it).
				status = `${deleteLead}${deleteLines.length ? ` Volumes: ${deleteLines.join(' ')}` : ''}`;
			} else if (r.state === 'failed' || r.state === 'cancelled') {
				deleteLead = r.state === 'failed' ? `The delete of ${deletedRef ?? r.service} failed. The service may still be listed: open it and use Delete again.` : `The delete of ${deletedRef ?? r.service} was cancelled. Nothing was deleted.`;
				deleteLines = r.volumes ?? [];
				deleteState = 'done';
				status = `${deleteLead}${deleteLines.length ? ` Volumes: ${deleteLines.join(' ')}` : ''}`;
			}
		} catch {
			/* the result is a courtesy: the queued notice stays */
		}
	}
	let status = $state('');
	let loading = $state(true);
	let alerts: Alerts | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		error = null;
		clearTimeout(clearTimer);
		status = announce ? 'Refreshing the list…' : status;
		try {
			const list = await listServices(c.signal);
			if (c !== ctrl) return;
			services = list;
			loadedAt = Date.now();
			collapsed = readCollapsed(list.map((x) => x.project), browserStorage());
			await checkDelete(c.signal);
			status = announce && deleteState !== 'done' ? `Updated. ${list.length} ${list.length === 1 ? 'service' : 'services'}.` : status;
			if (announce) clearLater();
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			// A12: the stale list is replaced by an honest "unknown" line.
			services = undefined;
			status = '';
			error = msg;
			await tick();
			alerts?.focus();
		} finally {
			if (c === ctrl) loading = false;
		}
		if (c === ctrl && !announce) void showAsked();
	}
	/** `#env-<project>` (the environment switcher): that project is opened and gets the focus. */
	async function showAsked(name = location.hash.startsWith('#env-') ? location.hash.slice(5) : '') {
		if (!name || !services?.some((s) => s.project === name)) return;
		clearFilter();
		collapsed = new Set([...collapsed].filter((p) => p !== name));
		await tick();
		const found = document.querySelector<HTMLElement>(`details[data-project="${CSS.escape(name)}"]`);
		found?.querySelector('summary')?.focus();
		found?.scrollIntoView({ block: 'start' });
	}
	// One timeout, started by the Refresh click, clears "Updated."; nothing runs while idle.
	let clearTimer: ReturnType<typeof setTimeout> | undefined;
	function clearLater() {
		clearTimeout(clearTimer);
		clearTimer = setTimeout(() => (status = ''), 8000);
	}
	onMount(async () => {
		void load(false);
		// Set after the region exists, so a screen reader announces it.
		if (notice) {
			await tick();
			status = notice;
		}
	});
	// After a queued delete the control that was used is gone: focus goes to the page status, which says what was queued.
	afterNavigate(async (nav) => {
		if (nav.type === 'enter' || !notice) return;
		await tick();
		await tick();
		alerts?.focusStatus();
	});
	onDestroy(() => {
		ctrl?.abort();
		clearTimeout(clearTimer);
	});

	// Stop and Start of a row (plan 0052).
	let power: PowerDialog | undefined = $state();
	const rowMenu = (r: Service) => powerEntries(r, isAdmin(), { stop: (s: PowerService) => void power?.stop(s), start: (s: PowerService) => void power?.start(s) });
	// One request at a time, said while it runs.
	let sending = false;
	function powerBegin(label: string) {
		if (sending) {
			status = 'Another action is running. Try again when it finishes.';
			return null;
		}
		sending = true;
		error = null;
		status = label;
		return () => (sending = false);
	}
	async function powerQueued(message: string) {
		await load(false);
		status = `${message} Use Refresh to see how it goes.`;
		await tick();
		alerts?.focusStatus();
	}

	// Apps a state restore held (plan 0046).
	const held = $derived((services ?? []).filter((s) => s.restore_held).map((s) => s.service));
	async function heldDone(message: string) {
		await load(false);
		status = message;
		await tick();
		alerts?.focusStatus();
	}
	async function heldFailed(e: unknown) {
		const msg = await loadErrorMessage(e);
		if (msg === undefined) return;
		status = '';
		error = msg;
		await tick();
		alerts?.focus();
	}

	// ---- filter, collapse (all in the browser, on the list already loaded: no request) ----
	let query = $state('');
	const asked = page.url.searchParams.get('show');
	let chip: Filter = $state(asked === 'attention' || asked === 'deploying' ? asked : 'all');
	let collapsed: Set<string> = $state(new Set());
	const browserStorage = () => {
		try {
			return localStorage;
		} catch {
			return undefined; // blocked: every project opens on each visit
		}
	};
	const filtering = $derived(query.trim() !== '' || chip !== 'all');
	const attn = (s: Service) => attentionOf(s).length > 0;
	const visible = $derived((services ?? []).filter((s) => matchesQuery(s, query) && matchesFilter(s, chip, attn)));
	const groups = $derived.by(() => {
		const by = new Map<string, Service[]>();
		for (const s of services ?? []) by.set(s.project, [...(by.get(s.project) ?? []), s]);
		return environmentOrder([...by.entries()]);
	});
	const shown = $derived.by(() => {
		const by = new Map<string, Service[]>();
		for (const s of visible) by.set(s.project, [...(by.get(s.project) ?? []), s]);
		return groups.filter(([p]) => by.has(p)).map(([p]) => [p, by.get(p)!] as [string, Service[]]);
	});
	const counts = $derived({
		all: (services ?? []).length,
		attention: (services ?? []).filter((s) => matchesQuery(s, query) && attn(s)).length,
		deploying: (services ?? []).filter((s) => matchesQuery(s, query) && matchesFilter(s, 'deploying', attn)).length,
		notdeployed: (services ?? []).filter((s) => matchesQuery(s, query) && s.state === 'not_deployed').length
	});
	const chips: { key: Filter; label: string }[] = [
		{ key: 'all', label: 'All' },
		{ key: 'attention', label: 'Needs attention' },
		{ key: 'deploying', label: 'Deploying' },
		{ key: 'notdeployed', label: 'Not deployed' }
	];
	// The live status follows the filter after a pause, so a screen reader is not interrupted on every keystroke.
	const showingNow = $derived(showingText(visible.length, (services ?? []).length, filtering));
	let showing = $state('');
	let showTimer: ReturnType<typeof setTimeout> | undefined;
	$effect(() => {
		const next = showingNow;
		clearTimeout(showTimer);
		if (next === '') showing = '';
		else showTimer = setTimeout(() => (showing = next), 400);
		return () => clearTimeout(showTimer);
	});
	// While a filter is on, a project with a match is open and one without is hidden; the stored state is not touched.
	const isOpen = (p: string) => filtering || !collapsed.has(p);
	function toggled(p: string, e: Event) {
		if (filtering) return;
		const open = (e.currentTarget as HTMLDetailsElement).open;
		if (open === !collapsed.has(p)) return; // set by the page itself
		const next = new Set(collapsed);
		if (open) next.delete(p);
		else next.add(p);
		collapsed = next;
		writeCollapsed(next, browserStorage());
	}
	/** One button: it opens all while one is closed. */
	const anyClosed = $derived(groups.some(([p]) => collapsed.has(p)));
	function setAll(open: boolean) {
		const next = open ? new Set<string>() : new Set(groups.map(([p]) => p));
		collapsed = next;
		writeCollapsed(next, browserStorage());
	}
	function clearFilter() {
		query = '';
		chip = 'all';
	}
	void COLLAPSED_KEY;

	const columns = [
		{ key: 'name', label: 'Service' },
		{ key: 'state', label: 'State', phone: 'state' },
		{ key: 'address', label: 'Address', phone: 'detail' },
		{ key: 'last', label: 'Last deploy', phone: 'detail' },
		{ key: 'act', label: 'Action' }
	];
	const colClasses = ['c-svc', 'c-state', 'c-addr', 'c-last', 'c-act'];
	const utcClock = (ms: number) => new Date(ms).toISOString().slice(11, 16) + ' UTC';
	/** The time of day of an event today's list shows ("02:23 UTC"). */
	const timeOfDay = (iso: string) => (Number.isNaN(Date.parse(iso)) ? 'at an unknown time' : new Date(iso).toISOString().slice(11, 16) + ' UTC');
</script>

<!-- A link to this page with another `#env-` is no navigation of the router. -->
<svelte:window onhashchange={() => void showAsked()} />

<svelte:head>
	<title>Services · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/projects">Projects</a> / List</p>
		<PageHeading>Services</PageHeading>
		{#if services && !error}<p class="sub">{services.length} {services.length === 1 ? 'service' : 'services'} in {groups.length} {groups.length === 1 ? 'project' : 'projects'} · loaded {utcClock(loadedAt)}</p>{/if}
	</div>
	<div class="actions">
		<RefreshButton onclick={() => !loading && load(true)} busy={loading} />
		{#if isAdmin()}<a class="primary" href="/services/new"><Icon name="plus" />New service</a>{/if}
	</div>
</div>

<Alerts {error} {status} bind:this={alerts} />
<PowerDialog bind:this={power} queued={powerQueued} failed={heldFailed} begin={powerBegin} say={(message) => (status = message)} />

{#if deleteState === 'done'}
	<div class="stack">
		<Card id="delete-result" title="Result of the delete" testid="delete-result">
			<div class="cardtext">
				<p>{deleteLead}</p>
				{#if deleteLines.length}
					<p>Volumes:</p>
					<ul>
						{#each deleteLines as l, i (i)}<li>{l}</li>{/each}
					</ul>
					{#if deleteLines.some((l) => /kept/i.test(l))}<p class="hint">A kept volume stays on this server with its data until you remove it yourself with Docker.</p>{/if}
				{/if}
			</div>
		</Card>
	</div>
{/if}

{#if error}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the services. Use Refresh to try again.</p>
{:else if services === undefined}
	<p class="note">Loading the services…</p>
{:else if services.length === 0}
	<Card id="empty" title="No services yet">
		<div class="cardtext">
			<p>A service is one app that ServerDock runs from a Docker image, keeps healthy and updates without taking it offline.</p>
			{#if isAdmin()}<p><a class="primary" href="/services/new">Deploy an image</a></p>{:else}<p>Creating one needs an administrator.</p>{/if}
			<p><a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Read the first-deploy guide (opens the website)</a></p>
		</div>
	</Card>
{:else}
	{#if held.length}<RestoreHold refs={held} done={heldDone} failed={heldFailed} />{/if}
	<div class="toolbar" role="group" aria-label="Filter services">
		<label class="sr" for="svc-q">Filter by name or image</label>
		<input class="search" id="svc-q" type="search" placeholder="Filter by name or image" bind:value={query} autocomplete="off" spellcheck="false" />
		{#if !screen.wide}
			{const all = $derived(shown.every(([p]) => isOpen(p)))}
			<button type="button" class="icon-only" title={all ? 'Collapse all projects' : 'Expand all projects'} onclick={() => !filtering && setAll(!all)} aria-disabled={filtering ? 'true' : undefined} aria-describedby={filtering ? 'tb-why' : undefined}><Icon name={all ? 'collapse' : 'expand'} /><span class="sr">{all ? 'Collapse all projects' : 'Expand all projects'}</span></button>
		{/if}
		<ul class="chips" role="list" {@attach reveal}>
			{#each chips as c (c.key)}
				<li><button type="button" class="chip" aria-pressed={chip === c.key} onclick={() => (chip = c.key)}>{c.label}{' '}<span class="n">{counts[c.key]}</span></button></li>
			{/each}
		</ul>
		{#if screen.wide}
			<div class="tb-r">
				<ViewToggle list />
				<button type="button" class="lnk" onclick={() => !filtering && setAll(anyClosed)} aria-disabled={filtering ? 'true' : undefined} aria-describedby={filtering ? 'tb-why' : undefined}>{anyClosed ? 'Expand' : 'Collapse'} all projects</button>
			</div>
		{/if}
		{#if filtering}<span id="tb-why" class="sr">Not available while a filter is on: clear the filter first.</span>{/if}
	</div>
	<p class="showing" role="status" data-testid="showing">{showing}{#if filtering && visible.length === 0}{' '}<button type="button" class="lnk" onclick={clearFilter}>Clear the filter</button>{/if}</p>

	{#each shown as [project, rows] (project)}
		{const all = $derived(groups.find(([p]) => p === project)?.[1] ?? rows)}
		<details class="proj" open={isOpen(project)} ontoggle={(e) => toggled(project, e)} data-project={project}>
			<summary>
				<svg class="chev" viewBox="0 0 20 20" aria-hidden="true" focusable="false"><path d="M7 4l6 6-6 6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg>
				<h2 class="pname"><span class="sr">Project </span>{project}</h2>
				{#if all[0]?.environment_of}<span class="envof">{all[0].environment} of {all[0].environment_of}</span>{/if}
				<span class="pcount">{all.length} {all.length === 1 ? 'service' : 'services'}{#if all[0]?.server && all[0].server !== 'local'}{' · '}on {all[0].server}{/if}</span>
				<span class="psum">
					{#each projectPills(all) as p (p.key)}<span class={['pill', { bad: p.bad }]}>{#if p.symbol}<Mark symbol={p.symbol} icon={p.icon} /> {/if}{p.text}</span>{/each}
				</span>
			</summary>
			<div class="tw svc">
				<ResponsiveTable
					hideCaption
					caption="Services in {project}"
					{columns}
					{colClasses}
					{rows}
					rowKey={(r: Service) => r.service}
					rowLabel={(r: Service) => r.service}
					empty="No services."
				>
					{#snippet phone(r: Service)}
						{const d = $derived(r.domains?.find((x) => x.primary) ?? r.domains?.[0])}
						{const l = $derived(r.last_deploy)}
						<Line
							facts={[d ? `${d.unicode || d.name}${(r.domains?.length ?? 0) > 1 ? ` and ${(r.domains?.length ?? 0) - 1} more` : ''}` : r.public_port ? `${appAddress(r.public_port)} (plain HTTP, public port)` : 'not exposed', builtHere(r.image_ref) ? (r.git ? 'built from Git' : 'uploaded folder') : r.image_ref, r.lock && 'locked', r.server && r.server !== 'local' && `on ${r.server}${r.server_status && r.server_status !== 'connected' ? ` (${statusMark(r.server_status).word}: its state may be out of date)` : ''}`]}
						>
							{#snippet name()}<a href={servicePath(r)}>{r.name}</a>{/snippet}
							{#snippet badge()}<StateBadge state={r.state} instances={r.instances} />{/snippet}
							{#snippet note()}
								{#if d && d.state !== 'secure'}<p><DomainState domain={d} />{#if d.state === 'needs_action' && d.message}{' · '}{splitHeading(d.message.heading).word}{/if}</p>{/if}
								{#if r.restore_held}<p><b>Held after a restore</b></p>{/if}
								{#if r.oom}<p><b>Out of memory {timeOfDay(r.oom.at)}</b></p>{/if}
								{#if r.push_check}<p><Badge icon={r.push_check.commit ? 'info' : 'warn'} word={r.push_check.warning ? 'Check the source' : r.push_check.commit ? 'Newer commit' : 'Commits not checked'} /></p>{/if}
								<div class="last">
									<p>
										{#if l}
											<a href={deployPath(r.project, r.name, l.number)}>Deploy #{l.number}</a> · <Mark symbol={deployStatusInfo(l.status).symbol} icon={deployStatusInfo(l.status).icon} /> {l.status === 'running' ? 'Deploying' : deployStatusInfo(l.status).word} · <time datetime={l.finished_at ?? l.created_at}>{relative(l.finished_at ?? l.created_at, loadedAt)}</time>{#if l.status === 'failed' && l.app_safe === 'yes' && r.active_deploy && r.active_deploy !== l.number}{' · '}#{r.active_deploy} still serving{/if}
										{:else}Never deployed{/if}
									</p>
									{#each rowMenu(r) as a (typeof a === 'string' ? a : a.label)}
										{#if typeof a !== 'string'}
											{const why = $derived(`why-phone-${r.service.replace('/', '-')}`)}
											<button type="button" class="line-button" onclick={() => !a.disabled && a.onpick?.()} aria-disabled={a.disabled ? 'true' : undefined} aria-describedby={a.why ? why : undefined}><Icon name={a.label === 'Start' ? 'play' : 'stop'} />{a.label}<span class="sr">{' '}{r.service}</span></button>
											{#if a.why}<p class="why" id={why}>{a.why}</p>{/if}
										{/if}
									{/each}
								</div>
							{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(r: Service, key: string, mode: 'table' | 'cards')}
						{#if key === 'name'}
							<a href={servicePath(r)} class={{ 'long-name': r.name.length > 16 }}>{r.name}</a>
							<span class="sl ell">{#if builtHere(r.image_ref)}{r.git ? 'Built from Git' : 'Uploaded folder'}{:else}<code>{r.image_ref}</code>{/if}</span>
						{:else if key === 'state'}
							<StateBadge state={r.state} instances={r.instances} />
							{#if r.lock}<span class="sl lockmark" data-testid="svc-locked"><Icon name="lock" /> Locked</span>{/if}
							{#if r.restore_held}<span class="sl oom"><b>Held after a restore</b></span>{/if}
							{#if r.push_check}<span class="sl" data-testid="svc-push-check"><Badge icon={r.push_check.commit ? 'info' : 'warn'} word={r.push_check.warning ? 'Check the source' : r.push_check.commit ? 'Newer commit' : 'Commits not checked'} /></span>{/if}
							{#if r.oom}<span class="sl oom"><b>Out of memory {timeOfDay(r.oom.at)}</b></span>{/if}
							{#if r.server && r.server !== 'local'}<span class="sl" data-testid="svc-server">on <a href={serverPath(r.server)}>{r.server}</a>{#if r.server_status && r.server_status !== 'connected'}{' · '}<span class="nw">{statusMark(r.server_status).word}</span>: its state may be out of date{/if}</span>{/if}
						{:else if key === 'address'}
							{const ds = $derived(r.domains ?? [])}
							{#if ds.length > 0}
								{const p = $derived(ds.find((x) => x.primary) ?? ds[0])}
								<code class="ell">{p.unicode || p.name}</code>
								<span class="sl"><DomainState domain={p} />{#if ds.length > 1}{' · '}and {ds.length - 1} more{/if}{#if p.state === 'needs_action' && p.message}{' · '}{splitHeading(p.message.heading).word}{/if}</span>
							{:else if r.public_port}
								<code class="ell tnw">{appAddress(r.public_port)}</code>
								<span class="sl">Plain HTTP, public port</span>
							{:else}
								Not exposed
							{/if}
						{:else if key === 'last'}
							{#if r.last_deploy}
								{const l = $derived(r.last_deploy)}
								{const st = $derived(deployStatusInfo(l.status))}
								{const at = $derived(l.finished_at ?? l.created_at)}
								{#if l.status === 'running' || l.status === 'queued'}
									<span class="res"><a href={deployPath(r.project, r.name, l.number)} class="badge-link"><Mark symbol={st.symbol} icon={st.icon} /> {l.status === 'queued' ? 'Queued' : 'Deploying'} #{l.number}</a></span>
								{:else}
									<span class="res"><a href={deployPath(r.project, r.name, l.number)}>{#if mode === 'cards'}Deploy{' '}{/if}#{l.number}</a> <span class={['nw', { 'bad-word': l.status === 'failed' }]}><Mark symbol={st.symbol} icon={st.icon} /> {st.word}</span></span>
								{/if}
								<span class="sl">
									<time datetime={at}>{relative(at, loadedAt)}</time>{#if mode === 'cards' && screen.wide}{' · '}{absolute(at)}{:else}<span class="sr">, {l.finished_at ? 'finished' : l.status === 'queued' ? 'queued' : 'started'} {absolute(at)}</span>{/if}{#if l.status === 'failed' && l.app_safe === 'yes' && r.active_deploy && r.active_deploy !== l.number}{' · '}#{r.active_deploy} still serving{/if}
								</span>
							{:else}
								Never deployed
							{/if}
						{:else if key === 'act'}
							<span class="act">
								{#each rowMenu(r) as a (typeof a === 'string' ? a : a.label)}
									{#if typeof a !== 'string'}
										{const why = $derived(`why-${mode}-${r.service.replace('/', '-')}`)}
										<button type="button" onclick={() => !a.disabled && a.onpick?.()} aria-disabled={a.disabled ? 'true' : undefined} aria-describedby={a.why ? why : undefined}><Icon name={a.label === 'Start' ? 'play' : 'stop'} />{a.label}<span class="sr">{' '}{r.service}</span></button>
										{#if a.why}<span class="sl" id={why}>{a.why}</span>{/if}
									{/if}
								{/each}
							</span>
						{/if}
					{/snippet}
				</ResponsiveTable>
			</div>
			<p class="pfoot"><a href={projectPath(project)}><span>Open {project}</span></a>{' · '}<a href="/services/environments?project={encodeURIComponent(all[0]?.environment_of || project)}">Environments<span class="sr">{' '}of {all[0]?.environment_of || project}{#if all[0]?.environment_of}, from {project}{/if}</span></a>{' · '}<a href="/services/previews?project={encodeURIComponent(all[0]?.environment_of || project)}">Previews<span class="sr">{' '}of {all[0]?.environment_of || project}{#if all[0]?.environment_of}, from {project}{/if}</span></a></p>
		</details>
	{/each}
{/if}

<style>
	.lockmark :global(.icon) {
		width: 0.875rem;
		height: 0.875rem;
		vertical-align: -0.125rem;
	}
	.toolbar {
		display: flex;
		flex-wrap: wrap;
		gap: 0.625rem;
		align-items: center;
		margin: 0 0 1rem;
	}
	.tb-r {
		margin-left: auto;
		display: flex;
		flex-wrap: wrap;
		gap: 0.375rem;
	}
	.lnk {
		min-height: var(--target);
		border: 0;
		background: none;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 600;
		text-decoration: underline;
		text-underline-offset: 3px;
		padding: 0 0.5rem;
	}
	.showing {
		margin: 0 0 0.75rem;
		min-height: 1.25rem;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.showing:empty {
		margin: 0;
		min-height: 0;
	}
	details.proj {
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		margin-bottom: 0.875rem;
	}
	summary {
		list-style: none;
		display: flex;
		align-items: center;
		gap: 0.75rem;
		flex-wrap: wrap;
		min-height: var(--target);
		padding: 0.5rem 1.125rem;
		border-radius: 0.75rem;
	}
	summary::-webkit-details-marker {
		display: none;
	}
	summary:hover {
		background: var(--surface-soft);
	}
	details[open] > summary {
		border-bottom: 1px solid var(--line);
		border-radius: 0.75rem 0.875rem 0 0;
	}
	.chev {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}
	details[open] .chev {
		transform: rotate(90deg);
	}
	@media (prefers-reduced-motion: no-preference) {
		.chev {
			transition: transform 0.15s;
		}
	}
	.pname {
		margin: 0;
		font-size: 1rem;
		font-weight: 700;
	}
	.envof {
		border: 1px solid var(--field);
		border-radius: 0.375rem;
		padding: 0 0.5rem;
		font-size: 0.78rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.pcount {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.psum {
		display: flex;
		gap: 0.375rem;
		flex-wrap: wrap;
		margin-left: auto;
	}
	.pill {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		font-size: 0.78rem;
		font-weight: 600;
		padding: 0.125rem 0.5625rem;
		border-radius: 999px;
		border: 1px solid var(--line-2);
		color: var(--muted);
		/* One line, unless large text on a narrow screen leaves no room for it. */
		max-width: 100%;
		overflow-wrap: anywhere;
	}
	/* A problem keeps its word, its icon and a red border, so a collapsed project never hides it. */
	.pill.bad {
		border-color: var(--red);
		color: var(--text);
	}
	/* Without colours a thicker border marks the problem and the pressed filter. */
	@media (forced-colors: active) {
		.pill.bad {
			border-width: 2px;
		}
	}
	.tw {
		padding: 0.25rem 1.125rem 0.625rem;
	}
	/* Five fixed shared widths, so the columns line up across projects. A long value is cut with an ellipsis (its full
	   text is in the title and in hidden text), never wrapped, so nothing scrolls sideways from 900 px up. */
	.svc :global(col.c-svc) {
		width: 29%;
	}
	.svc :global(col.c-state) {
		width: 15%;
	}
	.svc :global(col.c-addr) {
		width: 24%;
	}
	.svc :global(col.c-last) {
		width: 19%;
	}
	.svc :global(col.c-act) {
		width: 13%;
	}
	/* Narrow beside the menu: the badge and the button keep their width, the texts wrap. */
	@media (min-width: 56.25rem) and (max-width: 75rem) {
		.svc :global(col.c-state) {
			width: 8.5rem;
		}
		.svc :global(col.c-act) {
			width: 6.25rem;
		}
	}
	/* The same five columns under every project: the header row is said to screen readers, not repeated on screen. */
	.svc :global(thead) {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
	}
	.svc :global(tbody th),
	.svc :global(tbody td) {
		vertical-align: middle;
	}
	.svc :global(tbody th a) {
		font-weight: 600;
	}
	/* Stop or Start, at the end of the row (plan 0052). */
	.act {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		gap: 0.25rem 0.5rem;
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.sl code {
		font-size: 0.78rem;
	}
	/* The column is narrow: "Commits not checked" takes two lines rather than run into the next one. */
	.svc .sl :global(.badge) {
		white-space: normal;
		border-radius: 0.625rem;
	}
	/* A long address or image wraps to two lines and is then cut; the whole text is in the page for screen readers. */
	.ell {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		overflow-wrap: anywhere;
	}
	.ell code {
		overflow-wrap: anywhere;
	}
	.res {
		display: flex;
		gap: 0.375rem;
		align-items: center;
		flex-wrap: wrap;
	}
	.nw {
		white-space: nowrap;
	}
	.bad-word {
		font-weight: 700;
	}
	.oom b {
		color: var(--text);
	}
	.badge-link {
		font-weight: 600;
	}
	/* In the card layout (below 900 px) the values may wrap: there is room to read them whole. */
	@media (max-width: 56.24rem) {
		.ell {
			display: block;
			-webkit-line-clamp: unset;
			line-clamp: unset;
		}
	}
	/* The foot follows the last row without a strip between them. */
	.proj :global(table),
	.proj :global(.cards) {
		margin-bottom: 0;
	}
	.pfoot {
		margin: 0;
		color: var(--muted);
		font-size: 0.8125rem;
		padding: 0.25rem 1.25rem;
		border-top: 1px solid var(--line);
	}
	.pfoot a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	/* A phone: the project is a heading and its services are lines in one card, not cards in a card. */
	@media (max-width: 56.24rem) {
		summary {
			gap: 0.25rem 0.5rem;
			padding: 0.5rem 0.75rem;
		}
		.tw {
			padding: 0 0.75rem;
		}
		.tw :global(.lines li) {
			padding: 0.875rem 0;
		}
		.tw :global(.cards) {
			gap: 0;
		}
		.tw :global(.cards li) {
			margin: 0;
			padding: 0.875rem 0;
			border: 0;
			border-top: 1px solid var(--line);
			border-radius: 0;
			background: none;
		}
		/* The last deploy is one line: which and how it ended, and when at the other end. */
		.tw :global(.cards dd:has(> .res)) {
			display: flex;
			flex-wrap: wrap;
			justify-content: space-between;
			align-items: baseline;
			gap: 0 0.75rem;
		}
		.tw :global(.cards li:first-child) {
			border-top: 0;
		}
	}
	@media (max-width: 56.24rem) {
		.toolbar .search {
			flex: 1 1 0;
			min-width: 8rem;
		}
		.toolbar .chips {
			flex-basis: 100%;
		}
	}
	.last {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem 0.75rem;
	}
	.last > p:first-child {
		flex: 1;
		min-width: min(10rem, 100%);
	}
	.why {
		flex-basis: 100%;
		color: var(--muted);
	}
</style>
