<script lang="ts">
	// Settings > Updates > Server (Linux) updates (plan 0030 D10). Root does the work in its own unit; this card asks, then
	// follows the job the server queued (its fixed texts are the outcome) and reads the status file for the details. It never
	// says "done" before a run has ended, and after a restart it never says "done" until the server answers with a new boot.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Card from './Card.svelte';
	import FormDialog from './FormDialog.svelte';
	import type { FormSpec } from './FormDialog.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled } from './api';
	import { copyText } from './copy';
	import { autoWord, fresh, hostCheck, hostLog, hostPackages, hostReboot, hostStatus, hostUpgrade, installable, jobLive, needsRestart, runLive, type HostLog, type HostStatus } from './hostupdates';
	import { mutationMessage } from './services';
	import { GUIDE_TEXT } from './shield';
	import { absolute } from './time';

	/** Tells the page's step-up dialog why a code is asked for. */
	let { why }: { why: (text: string) => void } = $props();
	const GUIDE = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/safe-server-updates.md';
	const DOCKER = 'Docker is in this update. Installing it restarts Docker: every app stops for tens of seconds, then comes back. ServerDock checks them two minutes later.';
	const BACK = 'host-updates-restarted';
	const GIVE_UP = 10 * 60_000; // the reconnect screen stops waiting after about 10 minutes
	let s: HostStatus | undefined = $state();
	let log: HostLog | undefined = $state();
	let pk: { name: string; from?: string; to: string; security?: boolean }[] | undefined = $state();
	let pkMore = $state(0);
	let pkError = $state('');
	let pkOpen = $state(false);
	let pkFor = '';
	let downSince: Date | undefined = $state(); // the first failed poll of a streak: what is shown may be out of date
	let jobId = $state(0); // the job this page asked for and has not seen end
	let reconnect = $state(false); // the server is restarting: the page probes until it answers with another boot
	let gaveUp = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	let dialog: FormDialog | undefined = $state();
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
		if (pkOpen && next.list_sha256 && pk === undefined) void loadPackages();
	}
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
		void poll();
	});
	onDestroy(() => {
		gone = true;
		clearTimeout(timer);
		ctrl?.abort();
		document.removeEventListener('visibilitychange', visible);
	});

	async function ask(spec: FormSpec | undefined, go: () => Promise<{ job: number }>, reason: string) {
		if (!s) return;
		if (busy) {
			status = why1 || 'A run is in progress.';
			return;
		}
		const r = spec ? await dialog?.ask(spec) : { ok: true };
		if (!r?.ok) {
			error = null;
			status = 'Cancelled. Nothing was changed.';
			return;
		}
		error = null;
		status = 'Asking the server…';
		why(reason);
		try {
			jobId = (await go()).job;
			status = 'Requested. Waiting for the server to start it.';
			void poll();
		} catch (e) {
			status = '';
			if (e instanceof Cancelled) status = 'Cancelled. Nothing was changed.';
			else if (e instanceof ApiError) error = mutationMessage(e);
			else throw e;
			await tick();
			if (error) alerts?.focus();
		}
	}
	const check = () => ask(undefined, hostCheck, 'to check for server updates');
	const install = () => {
		if (!s) return;
		const sha = s.list_sha256 ?? '';
		return ask(
			{
				title: `Install ${s.pending} ${s.pending === 1 ? 'update' : 'updates'} on ${host}?`,
				lines: [
					'The package lists are refreshed first (unless they were refreshed in the last 5 minutes). If the list changed, nothing is installed and the new list is shown for review.',
					'Changed configuration files you edited are kept, and nothing is removed.',
					...(s.docker ? [DOCKER] : []),
					'It can take several minutes. This needs a fresh two-factor code.'
				],
				label: `Type ${host} to confirm`,
				value: '',
				match: host,
				invalid: `Type ${host} exactly.`,
				confirmHint: `Type ${host} exactly to turn this on.`,
				confirm: 'Install updates',
				working: 'Asking the server…',
				danger: true
			},
			() => hostUpgrade(host, sha),
			`to install updates on ${host}`
		);
	};
	const restart = () =>
		ask(
			{
				title: `Restart ${host}?`,
				lines: ['Every app stops, usually for a minute or two. This panel goes away and comes back by itself. After the boot, ServerDock checks every service.', "If the server does not come back, use your provider's console.", 'This needs a fresh two-factor code.'],
				label: `Type ${host} to confirm`,
				value: '',
				match: host,
				invalid: `Type ${host} exactly.`,
				confirmHint: `Type ${host} exactly to turn this on.`,
				confirm: 'Restart server',
				working: 'Asking the server…',
				danger: true
			},
			() => hostReboot(host),
			`to restart ${host}`
		);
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
	function toggled(e: Event) {
		pkOpen = (e.currentTarget as HTMLDetailsElement).open;
		if (pkOpen && pk === undefined) void loadPackages();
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
	const OFF = { off: 'Turned off on this server. Turn on: sudo serverdock host-updates enable', not_set_up: 'Not set up on this server yet. Run sudo serverdock upgrade on the server.', unavailable: 'Not available on this system (it needs Debian or Ubuntu, installed with sudo).' };
</script>

<FormDialog bind:this={dialog} />
<div bind:this={root}>
	<Card id="server-updates" title="Server (Linux) updates">
		{#snippet actions()}
			<button type="button" aria-label="Refresh server updates" onclick={() => poll()}>Refresh</button>
		{/snippet}
		<Alerts {error} {status} bind:this={alerts} />
		{#if downSince && !reconnect}<p class="txt" data-testid="host-stale"><StatusIcon name="warn" /> Could not reach the server since {clock(downSince)}. What you see may be out of date.</p>{/if}
		{#if !s}
			{#if downSince}
				<p class="txt">Could not read the state of the server updates.</p>
				<div class="hostacts"><button type="button" onclick={() => poll()}>Try again</button></div>
			{:else}<p class="note">Loading…</p>{/if}
		{:else if !on}
			<p class="txt" data-testid="host-off">{OFF[s.state as keyof typeof OFF] ?? OFF.unavailable}</p>
			<p class="txt"><a href={GUIDE} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}</a></p>
		{:else}
			{#if reconnect}
				<p class="txt reconnect" data-testid="host-reconnect"><StatusIcon name="info" /> Restarting {host}. This page reconnects by itself.{downSince ? ` The server is not answering yet (since ${clock(downSince)}).` : ''}</p>
			{/if}
			<p class="txt">Check looks for new Linux packages and refreshes the package lists; it installs nothing. Install applies them. Restart reboots the whole server and is only needed after some updates. Each action asks for a fresh two-factor code.</p>
			<dl class="kv">
				<dt>Pending</dt>
				<dd data-testid="host-pending">{#if s.checked}{s.pending} {s.pending === 1 ? 'update' : 'updates'}, {s.security} security{:else}Not checked yet{/if}</dd>
				<dt>Last check</dt>
				<dd>{s.last_check_at ? absolute(s.last_check_at) : 'Never'}</dd>
				<dt>Automatic security updates</dt>
				<dd>{autoWord(s.automatic)}</dd>
				<dt>Restart needed</dt>
				<dd>{s.restart_needed === 'on' ? 'Yes: updates were installed that need a restart' : s.restart_needed === 'off' ? 'No' : 'Not known'}</dd>
				{#if s.run}<dt>Latest run</dt><dd data-testid="host-run">{#if bad(s.run)}<StatusIcon name="error" />{' '}{/if}{words(s.run)}{s.run.finished_at ? ` (${absolute(s.run.finished_at)})` : ''}{s.run.message && !changed ? `. ${s.run.message}` : ''}</dd>{/if}
			</dl>
			{#if s.last_refusal && (!s.run || s.last_refusal.at > (s.run.finished_at ?? s.run.started_at))}<p class="txt" data-testid="host-refusal"><StatusIcon name="warn" /> The server refused the last {s.last_refusal.kind} ({absolute(s.last_refusal.at)}): {s.last_refusal.message}</p>{/if}
			{#if s.dpkg_interrupted}<p class="txt"><StatusIcon name="warn" /> An earlier install was interrupted. Run <code>sudo dpkg --configure -a</code> on the server first.</p>{/if}
			{#if changed}<p class="txt" data-testid="host-changed"><StatusIcon name="warn" /> The list changed. Review the new list below and install again.</p>{/if}
			{#if s.docker}<p class="txt"><StatusIcon name="warn" /> {DOCKER}</p>{/if}
			{#if s.checked && s.pending > 0}
				<details ontoggle={toggled} open={changed || pkOpen}>
					<summary>Show the {s.pending} {s.pending === 1 ? 'package' : 'packages'}</summary>
					{#if pkError}<p class="txt" role="alert"><StatusIcon name="error" /> {pkError}</p>
					{:else if pk}
						<ul class="plain" data-testid="host-packages">
							{#each pk as p (p.name)}<li>{p.name} {p.from ? `${p.from} to ` : ''}{p.to}{#if p.security}{' '}<strong><span aria-hidden="true">◆</span> Security</strong>{/if}</li>{/each}
						</ul>
						{#if pkMore}<p class="note">and {pkMore} more not listed.</p>{/if}
					{:else}<p class="note">Loading…</p>{/if}
				</details>
			{/if}
			{#if log && (live || jobId > 0 || log.text)}
				<h3 id="host-log-title">Update output</h3>
				<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log is reached by keyboard) -->
				<pre role="log" aria-live="off" aria-labelledby="host-log-title" tabindex="0" class="hostlog" data-testid="host-log" bind:this={logBox} onscroll={scrolled}>{log.text}</pre>
				{#if log.cut}<p class="note">Only the end of the output is shown.</p>{/if}
			{/if}
			<div class="hostacts">
				<button type="button" onclick={check} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>Check for server updates</button>
				{#if installable(s)}<button type="button" class="primary" onclick={install} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>Install updates…</button>
				{:else if !host}<span class="note">The server name is unknown. Install and Restart need it to confirm.</span>
				{:else if fresh(s) && s.pending === 0}<span class="note">Nothing to install at the last check.</span>
				{:else if s.checked}<span class="note">The last check is more than 24 hours old. Check again to install.</span>
				{:else}<span class="note">Check first.</span>{/if}
				{#if needsRestart(s) && host}<button type="button" onclick={restart} aria-disabled={busy ? 'true' : undefined} aria-describedby={busy && why1 ? 'host-why' : undefined}>Restart server…</button>{/if}
				{#if log?.text}<button type="button" onclick={copy}>Copy output</button>{/if}
			</div>
			{#if busy && why1}<p class="note" id="host-why" data-testid="host-busy">{why1}</p>{/if}
		{/if}
	</Card>
</div>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	.reconnect {
		font-weight: 600;
		margin-bottom: 1rem;
	}
	dl {
		margin-bottom: 1rem;
	}
	details {
		margin-bottom: 1rem;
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
	.hostacts {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1rem;
		margin-top: 0.5rem;
	}
	@media (max-width: 480px) {
		.hostacts {
			flex-direction: column;
			align-items: stretch;
		}
		.hostacts button {
			width: 100%;
		}
	}
</style>
