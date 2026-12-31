<script lang="ts">
	// The one dialog of a ServerDock update (plan 0054 D9, D11, D12): what is new, what happens, the real steps the
	// server reports, and what happened. It asks every 2 seconds while it is open, and says "updated" only when the new
	// version answers and its job has ended. Closing it stops nothing.
	import { goto } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
	import { ApiError, runAction, signedOutReason } from './api';
	import Dialog from './Dialog.svelte';
	import { releasePage, startUpdate, type Maintenance } from './maintenance';
	import { listServers } from './servers';
	import { notDone, sentence } from './services';
	import StatusIcon from './StatusIcon.svelte';
	import Steps from './Steps.svelte';
	import { getMaintenance } from './update.svelte';

	const STEPS = [
		['signature', 'Checking the signature'],
		['download', 'Downloading'],
		['jobs', 'Waiting for running jobs'],
		['backup', 'Backing up'],
		['restart', 'Restarting'],
		['checking', 'Checking']
	];
	const EVERY = 2000;
	const SILENT_AFTER = 5 * 60 * 1000;

	type Result = 'done' | 'notstarted' | 'deferred' | 'rolledback' | 'interrupted';

	let dialog: Dialog | undefined = $state();
	let closeButton: HTMLButtonElement | undefined = $state();
	let m: Maintenance | undefined = $state();
	let loadError = $state('');
	let startError = $state('');
	let starting = $state(false);
	/** The update this dialog follows; `theirs`: somebody else started it, so what it installs is not known here. */
	let job: { id: number; from: string; to: string; theirs: boolean } | undefined = $state();
	let result: Result | undefined = $state();
	let step = $state('');
	let waited = $state(false);
	let away = $state(false);
	let silent = $state(false);
	let terminals: { state: string; kind: string }[] | undefined = $state();
	let counted = $state(true);
	let servers = $state(0);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let awaySince: number | undefined;
	let turn = 0;
	let onclosed: (() => unknown) | undefined;

	function stop() {
		clearTimeout(timer);
		turn++;
		awaySince = undefined;
		away = silent = false;
	}
	onDestroy(stop);

	export function show(closed?: () => unknown) {
		onclosed = closed;
		stop();
		loadError = startError = '';
		dialog?.open();
		if (job && !result) return void poll(turn);
		void reload(turn);
	}

	/** Forgets what was followed and reads what there is now. */
	function reload(mine: number) {
		clearTimeout(timer);
		job = undefined;
		result = undefined;
		m = undefined;
		terminals = undefined;
		counted = true;
		servers = 0;
		loadError = '';
		return load(mine);
	}

	function follow(id: number, from: string, to: string, theirs = false) {
		job = { id, from, to, theirs };
		step = '';
		waited = false;
		result = undefined;
	}

	async function load(mine: number) {
		try {
			const out = await getMaintenance();
			if (mine !== turn) return;
			const j = out.update.job;
			// An update that somebody started already is followed, not offered again.
			if (j && (j.state === 'queued' || j.state === 'running')) {
				m = out;
				follow(j.id, out.update.current, out.update.latest ?? out.update.current, true);
				settle(out);
				return void (timer = setTimeout(() => poll(mine), EVERY));
			}
			if (!out.update.newer || !out.update.self_update) return void (m = out);
			const [list, hosts] = await Promise.all([
				runAction<{ terminals: { state: string; kind: string }[] }>('terminal.list').then(
					(o) => o.terminals.filter((t) => t.state !== 'ended'),
					() => undefined
				),
				listServers().then(
					(o) => o.servers.filter((s) => s.kind !== 'local' && s.status !== 'revoked').length,
					() => 0
				)
			]);
			if (mine !== turn) return;
			terminals = list;
			counted = !!list;
			servers = hosts;
			// Only now: "Update now" is not offered before what it ends has been counted.
			m = out;
		} catch (e) {
			if (mine !== turn || !(e instanceof ApiError)) return;
			if (e.signedOut) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			loadError = e.message;
		}
	}

	async function start() {
		const to = m?.update.latest;
		if (!to || starting) return;
		const mine = turn;
		starting = true;
		startError = '';
		try {
			const out = await startUpdate(to);
			follow(out.job_id, m?.update.current ?? '', to);
			if (mine !== turn) return;
			timer = setTimeout(() => poll(mine), EVERY);
			await tick();
			closeButton?.focus();
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (e.signedOut) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			// Somebody else started one meanwhile: it is followed. The refusal is shown only when there is none.
			if (e.status === 409 && mine === turn) await reload(mine);
			if (!job) startError = notDone('The update was not started: ', e);
		} finally {
			starting = false;
		}
	}

	async function poll(mine: number) {
		try {
			const out = await getMaintenance(AbortSignal.timeout(10_000));
			if (mine !== turn) return;
			awaySince = undefined;
			away = silent = false;
			m = out;
			settle(out);
		} catch (e) {
			if (mine !== turn) return;
			if (e instanceof ApiError && e.signedOut) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			// Away while it restarts. What cannot be seen is not called finished or failed.
			awaySince ??= Date.now();
			away = true;
			silent = Date.now() - awaySince >= SILENT_AFTER;
		}
		// settle() may have left the update it followed for a newer one, which load() follows.
		if (!job) return;
		if (result) {
			await tick();
			closeButton?.focus();
		} else timer = setTimeout(() => poll(mine), EVERY);
	}

	function settle(out: Maintenance) {
		const j = out.update.job;
		if (!job) return;
		// Only the newest update job is told: ours has ended and another, or none, took its place.
		if (!j || j.id !== job.id) return void reload(turn);
		if (j.step) step = j.step;
		if (j.step === 'jobs') waited = true;
		const current = out.update.current;
		if (j.state === 'succeeded') {
			if (job.theirs) job = { ...job, to: current };
			if (current === job.to) result = 'done';
		} else if (j.state === 'deferred') result = 'deferred';
		else if (j.state === 'failed' && j.error?.startsWith('rolled back')) {
			result = 'rolledback';
			step = 'checking';
		} else if (j.state === 'failed' || j.state === 'cancelled') {
			// The version that answers says more than the job: an update from the console ends the job too.
			result = current === job.to && current !== job.from ? 'done' : j.error === 'interrupted by restart' ? 'interrupted' : 'notstarted';
		}
	}

	const u = $derived(m?.update);
	const shown = $derived(STEPS.filter(([id]) => id !== 'jobs' || waited));
	const at = $derived(result === 'done' ? shown.length : shown.findIndex(([id]) => id === step));
	const open = $derived(terminals?.length ?? 0);
	// The server's own words decide whether it may be said.
	const unchanged = $derived(/nothing was (changed|swapped)/i.test(u?.job?.error ?? ''));
	// Only these steps are known to be on the way through a restart.
	const restarting = $derived(step === 'backup' || step === 'restart');
	const notes = $derived(u?.latest ? releasePage(u.releases_url, u.latest) : '');
	const before = $derived(u?.last && u.last.to === job?.to ? u.last.from : job?.from);
	const title = $derived(
		job
			? result === 'done'
				? 'ServerDock is updated'
				: result === 'notstarted'
					? 'The update did not start'
					: result === 'interrupted'
						? 'The update was interrupted'
					: result === 'deferred'
						? 'Not updated'
						: result === 'rolledback'
							? `${job.to} did not start properly`
							: silent
								? 'ServerDock does not answer yet'
								: `Updating to ${job.to}`
			: u?.newer
				? `ServerDock ${u.latest} is ready`
				: 'Update ServerDock'
	);
</script>

<Dialog bind:this={dialog} {title} headingFirst onclose={() => (stop(), onclosed?.())}>
	{#if job}
		{#if result !== 'done'}<Steps steps={shown.map(([, name]) => name)} {at} failed={!!result} />{/if}
		<p class="sr" role="status">{!result && !away && at >= 0 ? `Now: ${shown[at][1]}` : ''}</p>
		<div role="status">
			{#if result === 'done'}
				<p class="res"><StatusIcon name="ok" /> <span>ServerDock {job.to} is running.</span></p>
			{:else if result === 'notstarted'}
				<p class="res"><StatusIcon name="error" /> <span>The update did not start.{unchanged ? ' Nothing was changed.' : ''}</span></p>
				{#if u?.job?.error}<p>{sentence(u.job.error)}</p>{/if}
			{:else if result === 'interrupted'}
				<p class="res"><StatusIcon name="warn" /> <span>The update was interrupted. ServerDock {u?.current} is running.</span></p>
			{:else if result === 'deferred'}
				<p class="res"><StatusIcon name="warn" /> <span>Not updated: {u?.blocked_by || 'another job'} was still running. Try again later.</span></p>
			{:else if result === 'rolledback'}
				<p class="res"><StatusIcon name="error" /> <span>{job.to} did not start properly. {before} is back. Changes made in ServerDock during the try were discarded. Your apps were not touched.</span></p>
			{:else if silent}
				<p class="res"><StatusIcon name="warn" /> <span>ServerDock does not answer yet.</span></p>
				<p>To look, run <code>sudo serverdock status</code> on the server.</p>
			{:else if away}
				<p class="note">{restarting ? 'ServerDock does not answer while it restarts. This reconnects by itself.' : 'Cannot reach ServerDock right now. This keeps trying. The update may still be running.'}</p>
			{/if}
		</div>
		{#if !result}<p class="note">This goes on when you close the window.</p>{/if}
		<div class="actions">
			<button type="button" bind:this={closeButton} onclick={() => dialog?.close()}>Close</button>
			<!-- This page is still the old version's. -->
			{#if result === 'done'}<button type="button" class="primary" onclick={() => location.reload()}>Reload this page</button>{/if}
		</div>
	{:else}
		{#if loadError}
			<p class="res" role="alert"><StatusIcon name="error" /> <span>Could not read the update status: {loadError}</span></p>
			<p><button type="button" onclick={() => reload(turn)}>Try again</button></p>
		{:else if !u}
			<p class="note">Loading…</p>
		{:else if !u.newer}
			<p>ServerDock {u.current} is running. No newer version is known.</p>
		{:else}
			<p class="note">You run {u.current}.</p>
			{#if u.news?.length}
				<h3 id="update-news">New in {u.latest}</h3>
				<ul class="news" aria-labelledby="update-news">{#each u.news as n, i (i)}<li>{n}</li>{/each}</ul>
			{/if}
			{#if u.self_update}
				<p>Your apps keep running, but visitors may not reach them until ServerDock is back. The restart usually takes under a minute, longer if its database is migrated.</p>
				<p>ServerDock downloads and checks the signed release, then waits for running jobs (up to 10 minutes).</p>
				<p>If the new version does not start properly, ServerDock puts the current version back by itself, and changes made during the try are discarded.</p>
				{#if !counted}<p>The open terminals could not be counted: the update ends any there are.</p>{/if}
				{#if open}<p>{open === 1 ? '1 terminal is open: the update ends it.' : `${open} terminals are open: the update ends them.`}</p>{/if}
				{#if terminals?.some((t) => t.kind === 'host')}<p>The shell on the server is open: what runs in it is cut off.</p>{/if}
				{#if servers}<p>Connected servers keep working. Update their agents on the <a href="/servers" onclick={() => dialog?.close()}>Servers page</a>.</p>{/if}
			{:else}
				<p>This install cannot update itself (its program is not in the data directory). Update it with <code>sudo serverdock upgrade</code> on the server.</p>
			{/if}
			{#if notes}<p><a href={notes} target="_blank" rel="noopener noreferrer">Release notes for {u.latest} (opens GitHub)</a></p>{/if}
		{/if}
		{#if startError}<p class="res" role="alert"><StatusIcon name="error" /> <span>{startError}</span></p>{/if}
		<div class="actions">
			{#if u?.newer && u.self_update}
				<button type="button" onclick={() => dialog?.close()}>Later</button>
				<button type="button" class="primary" aria-disabled={starting ? 'true' : undefined} onclick={start}>{starting ? 'Starting…' : 'Update now'}</button>
			{:else}
				<button type="button" onclick={() => dialog?.close()}>Close</button>
			{/if}
		</div>
	{/if}
</Dialog>

<style>
	h3 {
		margin: 0 0 0.5rem;
		font-size: 1rem;
	}
	.news {
		margin: 0 0 1rem;
		padding: 0.75rem 1rem 0.75rem 2rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.actions {
		justify-content: flex-end;
	}
</style>
