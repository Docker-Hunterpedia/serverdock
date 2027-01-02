<script lang="ts">
	import Line from './Line.svelte';
	import Icon from './Icon.svelte';
	import { screen } from './screen.svelte';
	import RefreshButton from './RefreshButton.svelte';
	// The Updates tab of the server (plans 0030 D10 and 0049 S6). Root does the work in its own unit; this card asks, then
	// follows the job the server queued (its fixed texts are the outcome) and reads the status file for the details. It never
	// says "done" before a run has ended, and after a restart it never says "done" until the server answers with a new boot.
	import { afterRunning } from './host/run.svelte';
	import { afterNavigate, replaceState } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Card from './Card.svelte';
	import Badge from './Badge.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';
	import HostRun, { type Run, type Went } from './host/HostRun.svelte';
	import { readSettings } from './host/jobs';
	import { repairPackages } from './host/repair';
	import { onServerPages, readOwn, srv } from './host/current.svelte';
	import { setUpdates } from './host/switches';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError } from './api';
	import { arriveAt } from './arrive';
	import { copyText } from './copy';
	import { HOST_OFF } from './fixes';
	import { autoWord, fresh, hostCheck, hostLog, hostPackages, hostReboot, hostStatus, hostUpgrade, installable, jobLive, needsRestart, runLive, type HostLog, type HostStatus } from './hostupdates';
	import { mutationMessage } from './services';
	import { absolute } from './time';

	const DOCKER = 'Docker is in this update. Installing it restarts Docker: every app stops for tens of seconds, then comes back. ServerDock checks them two minutes later.';
	const BACK = 'host-updates-restarted';
	const GIVE_UP = 10 * 60_000; // the reconnect screen stops waiting after about 10 minutes
	let s: HostStatus | undefined = $state();
	let log: HostLog | undefined = $state();
	let pk: { name: string; from?: string; to: string; security?: boolean }[] | undefined = $state();
	let pkMore = $state(0);
	let pkError = $state('');
	let pkFor = '';
	let downSince: Date | undefined = $state(); // the first failed poll of a streak: what is shown may be out of date
	let jobId = $state(0); // the job this page asked for and has not seen end
	let reconnect = $state(false); // the server is restarting: the page probes until it answers with another boot
	let gaveUp = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	let dialog: HostRun | undefined = $state();
	/** Off, and this panel may turn it on. */
	let canTurnOn = $state(false);
	let alerts: Alerts | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let logBox: HTMLElement | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;
	let bootBefore = '';
	let reconnectAt = 0;
	let lastKey: string | undefined;
	let primed = false; // the first status is the starting point: nothing is announced for it
	let stick = true; // the log follows its end until the reader scrolls up
	let gone = false;

	const on = $derived(s?.state === 'on');
	const live = $derived(runLive(s));
	const busy = $derived(jobId > 0 || jobLive(s?.job) || live);
	const host = $derived(s?.hostname ?? '');
	const buttons = $derived(srv.jobs?.state === 'on');
	const changed = $derived(s?.run?.reason === 'changed');
	const why1 = $derived(live ? 'A run is in progress.' : jobId > 0 || jobLive(s?.job) ? 'A request is waiting for the server to start it.' : (s?.busy ?? ''));

	const clock = (d: Date) => d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
	const words = (r: NonNullable<HostStatus['run']>) => {
		const what = r.kind === 'upgrade' ? 'Install' : r.kind === 'reboot' ? 'Restart' : 'Check';
		if (r.kind === 'reboot') return r.state === 'failed' ? 'Restart failed' : r.state === 'rebooting' && !r.interrupted ? 'Restart in progress: the server is restarting' : 'Restart finished: the server is back';
		if (r.interrupted) return `${what} was interrupted`;
		return `${what} ${r.state === 'succeeded' ? 'finished' : r.state === 'running' ? 'running' : 'failed'}`;
	};
	const bad = (r: NonNullable<HostStatus['run']>) => r.state === 'failed' || (r.interrupted && r.kind !== 'reboot');
	const runText = (r: NonNullable<HostStatus['run']>) => `${words(r)}${r.message && r.reason !== 'changed' ? `. ${r.message}` : ''}`;

	function plan(ms: number) {
		clearTimeout(timer);
		if (!gone && !document.hidden) timer = setTimeout(poll, ms);
	}
	/** Runs a state change and, when it removed the control that had focus, moves focus to the card's heading. */
	async function keepFocus(change: () => void) {
		const inside = !!root?.contains(document.activeElement) && document.activeElement !== document.body;
		change();
		await tick();
		if (inside && !root?.contains(document.activeElement)) heading()?.focus();
	}
	function heading() {
		const h = document.getElementById('server-updates-title');
		h?.setAttribute('tabindex', '-1');
		return h;
	}
	async function poll() {
		if (gone) return; // a change that ends after the page was left reads nothing for it
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const next = await hostStatus(c.signal);
			if (c.signal.aborted) return;
			const l = next.run && next.run.kind !== 'reboot' && (runLive(next) || log?.seq !== next.run.seq || log.running) ? await hostLog(c.signal) : log;
			if (c.signal.aborted) return;
			// A new boot is the proof that the restart happened: reload, and say so after it.
			if (reconnect && next.boot_id !== bootBefore) {
				try {
					sessionStorage.setItem(BACK, '1');
				} catch {
					/* private mode: the reload still happens */
				}
				return location.reload();
			}
			await keepFocus(() => apply(next, l));
		} catch (e) {
			if (c.signal.aborted) return;
			if (e instanceof ApiError && e.status === 401) return; // the page's own sign-in handling takes over
			downSince ??= new Date();
		}
		if (reconnect && !gaveUp && Date.now() - reconnectAt > GIVE_UP) {
			gaveUp = true;
			error = 'Still not back after 10 minutes. Use your provider\'s console.';
		}
		if (jobId > 0 || jobLive(s?.job) || live || reconnect || downSince) plan(reconnect || downSince ? 5000 : 2000);
	}
	function apply(next: HostStatus, l: HostLog | undefined) {
		downSince = undefined;
		s = next;
		if (l !== log) log = l;
		if (next.list_sha256 !== pkFor) {
			pkFor = next.list_sha256 ?? '';
			pk = undefined;
			pkError = '';
		}
		const r = next.run;
		const j = next.job;
		const mine = jobId > 0 && !!j && j.id >= jobId;
		if (mine && !jobLive(j)) {
			// The job this page asked for has ended: its fixed text is the outcome.
			jobId = 0;
			reconnect = false;
			if (j!.state === 'failed') {
				status = '';
				error = j!.error || 'The server update failed.';
			} else {
				error = null;
				status = r ? runText(r) : 'The request finished.';
			}
			lastKey = r ? `${r.seq}:${r.state}:${r.interrupted}` : lastKey;
		} else {
			if (reconnect && !jobLive(j) && !live) reconnect = false;
			if (r && r.kind === 'reboot' && r.state === 'rebooting' && !r.interrupted && jobLive(j) && !reconnect) {
				reconnect = true;
				gaveUp = false;
				bootBefore = next.boot_id;
				reconnectAt = Date.now();
				status = `Restarting ${next.hostname}. This page reconnects by itself.`;
			}
			const key = r ? `${r.seq}:${r.state}:${r.interrupted}` : undefined;
			if (key !== lastKey) {
				if (primed && r && !reconnect) {
					// A repeat of the same state for a new run still differs by seq, so it is said again.
					if (bad(r) && jobId === 0) {
						status = '';
						error = runText(r);
					} else if (!bad(r)) {
						error = null;
						status = runText(r);
					}
				}
				lastKey = key;
			}
		}
		primed = true;
		if (next.state === 'on' && next.pending > 0 && next.list_sha256 && pk === undefined) void loadPackages();
	}
	let looked: () => void;
	const firstLook = new Promise<void>((r) => (looked = r));
	// "Restart server" in the menu of the server asks here, where the page finds its way back after it. The address says
	// so, also when this tab is open already.
	afterNavigate(async (nav) => {
		if (!nav.to?.url.searchParams.has('restart')) return;
		await firstLook;
		if (gone) return;
		replaceState(location.pathname, {});
		const not = 'The restart was not asked for.';
		if (!s) status = `${not} The state of the server updates could not be read.`;
		else if (s.state !== 'on') status = `${not} ${HOST_OFF[s.state as keyof typeof HOST_OFF] ?? HOST_OFF.unavailable}`;
		else if (!s.hostname) status = `${not} The server name is unknown.`;
		else if (busy) status = `${not} ${why1 || 'A run is in progress.'}`;
		else void restart();
	});
	const visible = () => (document.hidden ? clearTimeout(timer) : void poll());
	onMount(() => {
		document.addEventListener('visibilitychange', visible);
		try {
			if (sessionStorage.getItem(BACK)) {
				sessionStorage.removeItem(BACK);
				status = 'Back online after a restart. Services are being checked.';
				void tick().then(() => heading()?.focus());
			}
		} catch {
			/* no sessionStorage */
		}
		void poll().then(looked);
		arriveAt('server-updates');
	});
	onDestroy(() => {
		gone = true;
		clearTimeout(timer);
		ctrl?.abort();
		document.removeEventListener('visibilitychange', visible);
	});

	/** The server took the request: from here on this page follows the job. */
	function taken(w: Went) {
		error = null;
		jobId = (w as { job: number }).job;
		status = 'Requested. Waiting for the server to start it.';
		void tick().then(() => alerts?.focusStatus());
		void poll();
	}
	function blocked(): boolean {
		if (!busy) return false;
		status = why1 || 'A run is in progress.';
		return true;
	}
	async function check() {
		if (!s || blocked()) return;
		error = null;
		status = 'Asking the server…';
		try {
			taken(await hostCheck());
		} catch (e) {
			status = '';
			if (!(e instanceof ApiError)) throw e;
			error = mutationMessage(e);
			await tick();
			alerts?.focus();
		}
	}
	/** The words the server compares are its name, which is sent with the request: the question already names it. */
	const ask = (r: Omit<Run, 'code' | 'steps' | 'doing' | 'done' | 'hand'>, label: string, go: () => Promise<{ job: number }>) => dialog?.ask({ ...r, code: 'recent', doing: label, steps: [{ label, go }], done: '', hand: taken, onend: () => void poll() });
	const countText = $derived(s?.pending === 1 ? '1 update' : `${s?.pending ?? 0} updates`);
	const install = () => {
		if (!s || blocked()) return;
		const sha = s.list_sha256 ?? '';
		return ask(
			{
				title: `Install ${countText} on ${host}?`,
				happens: 'The server installs them now. It can take several minutes.',
				lines: ['The package lists are refreshed first. If the list changed, nothing is installed and the new list is shown.'],
				warnings: s.docker ? [DOCKER] : [],
				keeps: `${s.docker ? '' : 'Your apps keep running. '}Configuration files you edited are kept, and nothing is removed.`,
				confirm: `Install ${countText}`
			},
			'Installing updates',
			() => hostUpgrade(host, sha)
		);
	};
	const restart = () => {
		if (!s || blocked()) return;
		return ask(
			{
				title: `Restart ${host}?`,
				happens: 'Every app on it stops for 1 to 3 minutes, then starts again. This page goes away and comes back by itself.',
				lines: ["If the server does not come back, use your provider's console."],
				keeps: 'No file, volume or database is changed.',
				confirm: `Restart ${host}`,
				danger: true
			},
			'Restarting the server',
			() => hostReboot(host)
		);
	};
	const again = () => void Promise.all([poll(), onServerPages() && readOwn()]);
	const repair = () => dialog?.ask(repairPackages(again));
	const turnOn = () =>
		dialog?.ask(
			setUpdates(true, (ok) => {
				if (ok) canTurnOn = false;
				again();
			})
		);
	$effect(() => {
		if (s?.state !== 'off' || !buttons) return;
		readSettings().then(
			(x) => (canTurnOn = x.updates === 'off'),
			() => (canTurnOn = false) // the command stays
		);
	});
	async function loadPackages() {
		pkError = '';
		try {
			const out = await hostPackages();
			pk = out.packages;
			pkMore = out.more;
		} catch (x) {
			pk = undefined;
			pkError = x instanceof ApiError ? mutationMessage(x) : 'Could not load the list.';
		}
	}
	async function copy() {
		status = (await copyText(log?.text ?? '')) ? 'Output copied.' : 'Could not copy. Select the output and copy it.';
	}
	function scrolled() {
		if (logBox) stick = logBox.scrollTop + logBox.clientHeight >= logBox.scrollHeight - 8;
	}
	$effect(() => {
		void log?.text;
		if (stick && logBox) void tick().then(() => logBox && (logBox.scrollTop = logBox.scrollHeight));
	});
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(() => void poll()));
</script>

<HostRun bind:this={dialog} />
{#snippet refresh()}<RefreshButton onclick={() => poll()} label="Refresh server updates" />{/snippet}
<div bind:this={root} data-updates>
	{#if s && on}
		{#if reconnect}
			<div class="box" data-testid="host-reconnect"><p><StatusIcon name="info" /> <b>Restarting {host}.</b> This page reconnects by itself.{downSince ? ` The server is not answering yet (since ${clock(downSince)}).` : ''}</p></div>
		{/if}
		{#if s.dpkg_interrupted}
			<div class="box err" data-testid="host-interrupted">
				<p><StatusIcon name="error" /> <b>An update was interrupted.</b> Some packages are half installed.{#if !buttons}{' '}On the server: <code>sudo dpkg --configure -a</code>{/if}</p>
				{#if buttons}<button type="button" onclick={repair}>Repair update</button>{/if}
			</div>
		{/if}
		{#if needsRestart(s) && host && !reconnect}
			<div class="box" data-testid="host-restart-needed">
				<p><StatusIcon name="warn" /> <b>Restart needed.</b> Updates were installed that start working after a restart.</p>
				<button type="button" onclick={restart} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>Restart server</button>
			</div>
		{/if}
	{/if}
	<Card id="server-updates" title="Waiting updates" landmark={false}>
		{#snippet actions()}
			{#if s && on}
				{const small = $derived(!screen.wide && installable(s))}
				<button type="button" class={{ 'icon-only': small }} title={small ? 'Check for updates' : undefined} onclick={check} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>{#if small}<Icon name="refresh" />{/if}<span class={{ sr: small }}>Check for updates</span></button>
				{#if installable(s)}<button type="button" class="primary" onclick={install} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>Install {countText}</button>{/if}
			{:else}{@render refresh()}{/if}
		{/snippet}
		<Alerts {error} {status} bind:this={alerts} />
		{#if downSince && !reconnect}<p class="txt" data-testid="host-stale"><StatusIcon name="warn" /> Could not reach the server since {clock(downSince)}. What you see may be out of date.</p>{/if}
		{#if !s}
			{#if downSince}
				<p class="txt">Could not read the state of the server updates.</p>
				<button type="button" onclick={() => poll()}>Try again</button>
			{:else}<p class="note">Loading…</p>{/if}
		{:else if !on}
			{#if canTurnOn}
				<p class="txt" data-testid="host-off">System updates from the dashboard are off. Turned on, administrators can install updates and restart the server from here.</p>
				<button type="button" class="primary" onclick={turnOn}>Turn on system updates</button>
			{:else}<p class="txt" data-testid="host-off">{HOST_OFF[s.state as keyof typeof HOST_OFF] ?? HOST_OFF.unavailable}</p>{/if}
		{:else}
			{#if busy && why1}<p class="note" id="host-why" data-testid="host-busy">{why1}</p>{/if}
			<p class="txt" data-testid="host-pending">{#if s.checked}{s.pending ? `${countText}, ${s.security} security.` : 'Everything was up to date at the last check.'}{:else}Not checked yet.{/if} <span class="note">{s.last_check_at ? `Last check: ${absolute(s.last_check_at)}.` : ''}{!host ? ' The server name is unknown. Install and restart need it.' : s.checked && !fresh(s) ? ' That is more than 24 hours ago: check again to install.' : ''}</span></p>
			{#if s.last_refusal && (!s.run || s.last_refusal.at > (s.run.finished_at ?? s.run.started_at))}<p class="txt" data-testid="host-refusal"><StatusIcon name="warn" /> The server refused the last {s.last_refusal.kind} ({absolute(s.last_refusal.at)}): {s.last_refusal.message}</p>{/if}
			{#if changed}<p class="txt" data-testid="host-changed"><StatusIcon name="warn" /> The list changed. Review the new list below and install again.</p>{/if}
			{#if s.docker}<p class="txt"><StatusIcon name="warn" /> {DOCKER}</p>{/if}
			{#if s.checked && s.pending > 0}
				{#if pkError}<p class="txt" role="alert"><StatusIcon name="error" /> {pkError} <button type="button" onclick={loadPackages}>Try again</button></p>
				{:else if pk}
					<div data-testid="host-packages">
						<ResponsiveTable
							caption="Waiting updates"
							hideCaption
							columns={[
								{ key: 'name', label: 'Package' },
								{ key: 'kind', label: 'Kind', phone: 'state' },
								{ key: 'from', label: 'Installed', phone: 'row' },
								{ key: 'to', label: 'New', phone: 'row' }
							]}
							rows={pk}
							rowKey={(p) => p.name}
							rowLabel={(p) => p.name}
							empty="Everything is up to date."
						>
							{#snippet phone(p)}
								<Line facts={[p.from ? `${p.from} to ${p.to}` : `new package, ${p.to}`]}>
									{#snippet name()}<code>{p.name}</code>{/snippet}
									{#snippet badge()}{#if p.security}<Badge icon="high" word="Security" />{/if}{/snippet}
								</Line>
							{/snippet}
							{#snippet cell(p, key)}
								{#if key === 'name'}<code>{p.name}</code>
								{:else if key === 'kind'}{#if p.security}<Badge icon="high" word="Security" />{:else}Other{/if}
								{:else}<code class="ver">{key === 'from' ? p.from || 'New package' : p.to}</code>{/if}
							{/snippet}
						</ResponsiveTable>
					</div>
					{#if pkMore}<p class="note">and {pkMore} more not listed.</p>{/if}
				{:else}<p class="note">Loading the list…</p>{/if}
			{/if}
		{/if}
	</Card>

	{#if s && on}
		<div class="after">
			<Card id="history" title="Latest run" landmark={false}>
				{#snippet actions()}{@render refresh()}{/snippet}
				{#if s.run}
					<p class="run" data-testid="host-run"><StatusIcon name={bad(s.run) ? 'error' : live ? 'info' : 'ok'} /><span>{words(s.run)}{s.run.message && !changed ? `. ${s.run.message}` : ''}</span><span class="when">{absolute(s.run.finished_at ?? s.run.started_at)}</span></p>
				{:else}<p class="note">Nothing was run from here yet.</p>{/if}
				{#if log && (live || jobId > 0 || log.text)}
					<div class="logtop"><h3 id="host-log-title">Update output</h3>{#if log.text}<button type="button" onclick={copy}>Copy output</button>{/if}</div>
					<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log is reached by keyboard) -->
					<pre role="log" aria-live="off" aria-labelledby="host-log-title" tabindex="0" class="hostlog" data-testid="host-log" bind:this={logBox} onscroll={scrolled}>{log.text}</pre>
					{#if log.cut}<p class="note">Only the end of the output is shown.</p>{/if}
				{/if}
				<p class="hint">Automatic security updates: {autoWord(s.automatic).toLowerCase()}. <a href="/servers/local/settings">Change it</a></p>
			</Card>
		</div>
	{/if}
</div>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	.box {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.box.err {
		border-color: var(--red);
	}
	.box p {
		margin: 0;
	}
	.ver {
		font-size: 0.8125rem;
	}
	.after {
		margin-top: 1.125rem;
	}
	.run {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		gap: 0.625rem;
		margin: 0 0 0.75rem;
		overflow-wrap: anywhere;
	}
	.when {
		color: var(--faint);
	}
	@media (max-width: 40rem) {
		.run {
			grid-template-columns: 1rem minmax(0, 1fr);
		}
		.when {
			grid-column: 2;
		}
	}
	.logtop {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
	}
	.logtop h3 {
		margin: 0;
	}
	.hostlog {
		max-height: 18rem;
		overflow: auto;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		padding: 0.5rem 0.75rem;
		border: 1px solid var(--line, currentColor);
		border-radius: 0.375rem;
		margin: 0 0 0.75rem;
	}
	.hostlog:focus-visible {
		outline: var(--focus-width, 3px) solid var(--focus, currentColor);
		outline-offset: 2px;
	}
	@media (forced-colors: active) {
		.hostlog:focus-visible {
			outline: 3px solid Highlight;
		}
	}
</style>
