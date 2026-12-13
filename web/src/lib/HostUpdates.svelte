<script lang="ts">
	// Settings > Updates > Server (Linux) updates (plan 0030 D10). Root does the work in its own unit; this card asks, then
	// follows what root writes. It never says "done" before a run has ended, and after a restart it never says "done" at all.
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Card from './Card.svelte';
	import FormDialog from './FormDialog.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled } from './api';
	import { copyText } from './copy';
	import type { FormSpec } from './FormDialog.svelte';
	import { hostCheck, hostLog, hostPackages, hostReboot, hostStatus, hostUpgrade, installable, needsRestart, autoWord, runLive, type HostLog, type HostPackages, type HostStatus } from './hostupdates';
	import { mutationMessage } from './services';
	import { GUIDE_TEXT } from './shield';
	import { absolute } from './time';

	/** Tells the page's step-up dialog why a code is asked for. */
	let { why }: { why: (text: string) => void } = $props();
	const DOCKER = 'Docker is in this update. Installing it restarts Docker: every app stops for tens of seconds, then comes back. ServerDock checks them two minutes later.';
	const GUIDE = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/safe-server-updates.md';
	let s: HostStatus | undefined = $state();
	let log: HostLog | undefined = $state();
	let pk: HostPackages | undefined = $state();
	let failed = $state(false);
	let waiting = $state(false); // a request was queued and root has not shown a run yet
	let reconnect = $state(false); // the server is restarting: the page probes until it answers with another boot
	let lost = $state(false); // a probe failed while the server restarts
	let announce = $state('');
	let error: string | null = $state(null);
	let status = $state('');
	let dialog: FormDialog | undefined = $state();
	let alerts: Alerts | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;
	let seqBefore = 0;
	let bootBefore = '';
	let since = 0;
	let gone = false;

	const on = $derived(s?.state === 'on');
	const live = $derived(runLive(s));
	const busy = $derived(waiting || live || !!s?.busy);
	const changed = $derived(s?.run?.reason === 'changed');

	function plan(ms: number) {
		clearTimeout(timer);
		if (!gone && !document.hidden) timer = setTimeout(poll, ms);
	}
	async function poll() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const next = await hostStatus(c.signal);
			if (c.signal.aborted) return;
			s = next;
			failed = false;
			const r = next.run;
			if (r?.kind === 'reboot' && r.state === 'rebooting' && !r.interrupted && !reconnect) [reconnect, bootBefore] = [true, next.boot_id];
			else if (reconnect && !(r?.kind === 'reboot' && r.state === 'rebooting')) reconnect = false; // it refused to restart: the run says so
			if (reconnect && lost && next.boot_id !== bootBefore) return location.reload(); // only after a failed probe and a new boot
			// The output of a run that ended stays readable: asked once per run, and again while it runs.
			if (r && r.kind !== 'reboot' && (runLive(next) || log?.seq !== r.seq || log.running)) log = await hostLog(c.signal);
			const seen = !!next.run && next.run.seq !== seqBefore && !runLive(next);
			const refused = !!next.last_refusal && Date.parse(next.last_refusal.at) >= since;
			if (waiting && (seen || refused || Date.now() - since > 120_000)) waiting = false;
			const word = next.run ? `${next.run.kind} ${next.run.state}` : '';
			if (word !== announce && next.run && next.run.seq !== seqBefore) announce = word;
		} catch (e) {
			if (c.signal.aborted) return;
			if (reconnect) lost = true; // the server is going or has gone: keep probing
			else if (e instanceof ApiError && e.status !== 401) failed = true;
		}
		if (waiting || live || reconnect) plan(reconnect ? 5000 : 2000);
	}
	const visible = () => (document.hidden ? clearTimeout(timer) : void poll());
	onMount(() => {
		document.addEventListener('visibilitychange', visible);
		void poll();
	});
	onDestroy(() => {
		gone = true;
		clearTimeout(timer);
		ctrl?.abort();
		document.removeEventListener('visibilitychange', visible);
	});

	async function ask(spec: FormSpec | undefined, go: () => Promise<{ job: number }>, said: string, reason: string) {
		if (busy || !s) return;
		const r = spec ? await dialog?.ask(spec) : { ok: true };
		if (!r?.ok) return void (status = 'Cancelled. Nothing was changed.');
		error = null;
		why(reason);
		status = 'Asking the server…';
		try {
			seqBefore = s.run?.seq ?? 0;
			bootBefore = s.boot_id;
			since = Date.now() - 2000;
			await go();
			waiting = true;
			log = undefined;
			status = said;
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
	const host = $derived(s?.hostname ?? 'this-server');
	const check = () => ask(undefined, hostCheck, 'Check requested. Waiting for the server to start it.', 'to check for server updates');
	const install = () =>
		s &&
		ask(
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
				confirm: 'Install updates',
				working: 'Asking the server…',
				danger: true
			},
			() => hostUpgrade(host),
			'Install requested. Waiting for the server to start it.',
			`to install updates on ${host}`
		);
	const restart = () =>
		ask(
			{
				title: `Restart ${host}?`,
				lines: ['Every app stops, usually for a minute or two. This panel goes away and comes back by itself. After the boot, ServerDock checks every service.', 'If the server does not come back, use your provider\'s console.', 'This needs a fresh two-factor code.'],
				label: `Type ${host} to confirm`,
				value: '',
				match: host,
				invalid: `Type ${host} exactly.`,
				confirm: 'Restart server',
				working: 'Asking the server…',
				danger: true
			},
			() => hostReboot(host),
			'Restart requested. Waiting for the server.',
			`to restart ${host}`
		);
	async function packages(e: Event) {
		if (!(e.currentTarget as HTMLDetailsElement).open) return;
		try {
			pk = await hostPackages();
		} catch (x) {
			if (x instanceof ApiError) error = mutationMessage(x);
		}
	}
	async function copy() {
		status = (await copyText(log?.text ?? '')) ? 'Output copied.' : 'Could not copy. Select the output and copy it.';
	}
	const runWords = (r: NonNullable<HostStatus['run']>) =>
		`${r.kind === 'upgrade' ? 'Install' : r.kind === 'reboot' ? 'Restart' : 'Check'} ${r.state === 'succeeded' ? 'finished' : r.state === 'running' ? 'running' : r.state === 'rebooting' ? (r.interrupted ? 'was followed by a restart' : 'in progress: the server is restarting') : r.interrupted ? 'was interrupted' : 'failed'}`;
	const OFF = { off: 'Turned off on this server. Turn on: sudo serverdock host-updates enable', not_set_up: 'Not set up on this server yet. Run sudo serverdock upgrade on the server.', unavailable: 'Not available on this system (it needs Debian or Ubuntu, installed with sudo).' };
</script>

<FormDialog bind:this={dialog} />
<Card id="server-updates" title="Server (Linux) updates">
	{#snippet actions()}
		<button type="button" onclick={() => poll()}>Refresh</button>
	{/snippet}
	<Alerts {error} {status} bind:this={alerts} />
	{#if !s}
		<p class="note">{failed ? 'Could not read the state of the server updates.' : 'Loading…'}</p>
	{:else if !on}
		<p class="txt" data-testid="host-off">{OFF[s.state as keyof typeof OFF] ?? OFF.unavailable}</p>
		<p class="txt"><a href={GUIDE} target="_blank" rel="noopener noreferrer">{GUIDE_TEXT}</a></p>
	{:else}
		<dl class="kv">
			<dt>Pending</dt>
			<dd data-testid="host-pending">{#if s.checked}{s.pending} {s.pending === 1 ? 'update' : 'updates'}, {s.security} security{:else}Not checked yet{/if}</dd>
			<dt>Last check</dt>
			<dd>{s.last_check_at ? absolute(s.last_check_at) : 'Never'}</dd>
			<dt>Automatic security updates</dt>
			<dd>{autoWord(s.automatic)}</dd>
			<dt>Restart needed</dt>
			<dd>{s.restart_needed === 'on' ? 'Yes: updates were installed that need a restart' : s.restart_needed === 'off' ? 'No' : 'Not known'}</dd>
			{#if s.run}<dt>Latest run</dt><dd data-testid="host-run">{runWords(s.run)}{s.run.finished_at ? ` (${absolute(s.run.finished_at)})` : ''}{s.run.message ? `. ${s.run.message}` : ''}</dd>{/if}
		</dl>
		{#if s.last_refusal && (!s.run || s.last_refusal.at > (s.run.finished_at ?? s.run.started_at))}<p class="txt" data-testid="host-refusal"><StatusIcon name="warn" /> The server refused the last {s.last_refusal.kind} ({absolute(s.last_refusal.at)}): {s.last_refusal.message}</p>{/if}
		{#if s.dpkg_interrupted}<p class="txt"><StatusIcon name="warn" /> An earlier install was interrupted. Run <code>sudo dpkg --configure -a</code> on the server first.</p>{/if}
		{#if changed}<p class="txt"><StatusIcon name="warn" /> The list changed. Review the new list below and install again.</p>{/if}
		{#if s.docker}<p class="txt"><StatusIcon name="warn" /> {DOCKER}</p>{/if}
		{#if s.checked && s.pending > 0}
			<details ontoggle={packages} open={changed}>
				<summary>Show the {s.pending} {s.pending === 1 ? 'package' : 'packages'}</summary>
				{#if pk}
					<ul class="plain" data-testid="host-packages">
						{#each pk.packages as p (p.name)}<li>{p.name} {p.from ? `${p.from} to ` : ''}{p.to}{#if p.security}{' '}<strong><span aria-hidden="true">◆</span> Security</strong>{/if}</li>{/each}
					</ul>
					{#if pk.more}<p class="note">and {pk.more} more not listed.</p>{/if}
				{:else}<p class="note">Loading…</p>{/if}
			</details>
		{/if}
		{#if reconnect}
			<p class="txt" data-testid="host-reconnect" role="status">Restarting {host}. This page reconnects by itself.{lost ? ' The server is not answering yet.' : ''}</p>
		{/if}
		{#if log && (live || waiting || log.text)}
			<h3 id="host-log-title">Update output</h3>
			<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log is reached by keyboard) -->
			<pre role="log" aria-live="off" aria-labelledby="host-log-title" tabindex="0" class="hostlog" data-testid="host-log">{log.text}</pre>
			{#if log.cut}<p class="note">Only the end of the output is shown.</p>{/if}
		{/if}
		<p class="sr" role="status" data-testid="host-announce">{announce}</p>
		<div class="acts">
			<button type="button" onclick={check} aria-disabled={busy ? 'true' : undefined}>Check now</button>
			{#if installable(s)}<button type="button" class="primary" onclick={install} aria-disabled={busy ? 'true' : undefined}>Install updates…</button>
			{:else}<span class="note">{s.checked && s.pending === 0 ? 'Nothing to install.' : 'Check first.'}</span>{/if}
			{#if needsRestart(s)}<button type="button" onclick={restart} aria-disabled={busy ? 'true' : undefined}>Restart server…</button>{/if}
			{#if log?.text}<button type="button" onclick={copy}>Copy output</button>{/if}
		</div>
		{#if s.busy}<p class="note" data-testid="host-busy">{s.busy}</p>{/if}
	{/if}
</Card>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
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
</style>
