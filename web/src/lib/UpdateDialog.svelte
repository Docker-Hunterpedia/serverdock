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

	type Result = 'done' | 'notstarted' | 'deferred' | 'rolledback';

	let dialog: Dialog | undefined = $state();
	let closeButton: HTMLButtonElement | undefined = $state();
	let m: Maintenance | undefined = $state();
	let loadError = $state('');
	let startError = $state('');
	let starting = $state(false);
	/** The update this dialog follows. */
	let job: { id: number; from: string; to: string } | undefined = $state();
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
	let onclosed: (() => void) | undefined;

	function stop() {
		clearTimeout(timer);
		turn++;
		awaySince = undefined;
		away = silent = false;
	}
	onDestroy(stop);

	export function show(closed?: () => void) {
		onclosed = closed;
		stop();
		loadError = startError = '';
		dialog?.open();
		if (job && !result) return void poll(turn);
		job = undefined;
		result = undefined;
		m = undefined;
		void load(turn);
	}

	function follow(id: number, from: string, to: string) {
		job = { id, from, to };
		step = '';
		waited = false;
		result = undefined;
	}

	async function load(mine: number) {
		try {
			const out = await getMaintenance();
			if (mine !== turn) return;
			m = out;
			const j = out.update.job;
			// An update that somebody started already is followed, not offered again.
			if (j && (j.state === 'queued' || j.state === 'running')) {
				follow(j.id, out.update.current, out.update.latest ?? out.update.current);
				settle(out);
				return void (timer = setTimeout(() => poll(mine), EVERY));
			}
			if (!out.update.newer || !out.update.self_update) return;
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
			startError = notDone('The update was not started: ', e);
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
			if (step === 'backup') step = 'restart';
		}
		if (result) {
			await tick();
			closeButton?.focus();
		} else timer = setTimeout(() => poll(mine), EVERY);
	}

	function settle(out: Maintenance) {
		const j = out.update.job;
		if (!job || !j || j.id !== job.id) return;
		if (j.step) step = j.step;
		if (j.step === 'jobs') waited = true;
		if (j.state === 'succeeded') {
			if (out.update.current === job.to) result = 'done';
		} else if (j.state === 'deferred') result = 'deferred';
		else if (j.state === 'failed' && j.error?.startsWith('rolled back')) {
			result = 'rolledback';
			step = 'checking';
		} else if (j.state === 'failed' || j.state === 'cancelled') result = 'notstarted';
	}

	const u = $derived(m?.update);
	const shown = $derived(STEPS.filter(([id]) => id !== 'jobs' || waited));
	const at = $derived(result === 'done' ? shown.length : shown.findIndex(([id]) => id === step));
	const open = $derived(terminals?.length ?? 0);
	const notes = $derived(u?.latest ? releasePage(u.releases_url, u.latest) : '');
	const before = $derived(u?.last && u.last.to === job?.to ? u.last.from : job?.from);
	const title = $derived(
		job
			? result === 'done'
				? 'ServerDock is updated'
				: result === 'notstarted'
					? 'The update did not start'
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
		<p class="sr" role="status">{!result && at >= 0 ? `Now: ${shown[at][1]}` : ''}</p>
		<div role="status">
			{#if result === 'done'}
				<p class="res"><StatusIcon name="ok" /> <span>ServerDock {job.to} is running.</span></p>
			{:else if result === 'notstarted'}
				<p class="res"><StatusIcon name="error" /> <span>The update did not start. Nothing was changed.</span></p>
				{#if u?.job?.error}<p>{sentence(u.job.error)}</p>{/if}
			{:else if result === 'deferred'}
				<p class="res"><StatusIcon name="warn" /> <span>Not updated: {u?.blocked_by || 'another job'} was still running. Try again later.</span></p>
			{:else if result === 'rolledback'}
				<p class="res"><StatusIcon name="error" /> <span>{job.to} did not start properly. {before} is back. Changes made in ServerDock during the try were discarded. Your apps were not touched.</span></p>
			{:else if silent}
				<p class="res"><StatusIcon name="warn" /> <span>ServerDock does not answer yet.</span></p>
				<p>To look, run <code>sudo serverdock status</code> on the server.</p>
			{:else if away}
				<p class="note">ServerDock does not answer while it restarts. This reconnects by itself.</p>
			{/if}
		</div>
		{#if !result}<p class="note">This goes on when you close the window.</p>{/if}
		<div class="actions">
			<button type="button" bind:this={closeButton} onclick={() => dialog?.close()}>Close</button>
		</div>
	{:else}
		{#if loadError}
			<p class="res" role="alert"><StatusIcon name="error" /> <span>Could not read the update status: {loadError}</span></p>
		{:else if !u}
			<p class="note">Loading…</p>
		{:else if !u.newer}
			<p>ServerDock {u.current} is running. No newer version is known.</p>
		{:else}
			<p class="note">You run {u.current}.</p>
			{#if u.news?.length}<ul class="news" aria-label="New in {u.latest}">{#each u.news as n (n)}<li>{n}</li>{/each}</ul>{/if}
			{#if u.self_update}
				<p>Apps keep running. The proxy and this dashboard are away while ServerDock restarts, usually under a minute, longer if its database is migrated.</p>
				<p>It first waits for running jobs (up to 10 minutes), verifies the signed release and checks the new program.</p>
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
