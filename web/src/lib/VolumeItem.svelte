<script lang="ts">
	// One volume: its schedule, its copies and the volumes kept beside it (plan 0042, B). Every change is the server's answer:
	// a restore or a switch is said as queued, never as done.
	import { tick, untrack } from 'svelte';
	import { giveUpAfter, runAction, type ActionInput } from './api';
	import type { components } from './api-types';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import FormDialog from './FormDialog.svelte';
	import LoadDialog from './LoadDialog.svelte';
	import LoadStatus from './LoadStatus.svelte';
	import { lastLoad, loadLine, type Load } from './loads';
	import { isAdmin } from './me.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import type { Targets } from './targets';
	import { noteLines } from './upgrades';
	import TargetSelect from './TargetSelect.svelte';
	import { absolute } from './time';
	import { LIVE_SAYS, MODE_WORDS, SPARE_STATE, STOP_SAYS, changedWords, copyWords, howLong, restoreWords, sizeWords, spareKind, spareWhy, type Copy, type Spare, type Volume } from './volumes';

	type Props = {
		service: string;
		/** A preview's volume is not backed up. */
		preview?: boolean;
		/** The enrolled server the app runs on, '' for this server. */
		server?: string;
		v: Volume;
		targets: Targets['targets'];
		hasTarget: boolean;
		busy: boolean;
		act: (label: string, run: () => Promise<string>) => Promise<boolean>;
		say: (s: string) => void;
		fail: (e: unknown) => Promise<void>;
	};
	let { service, preview = false, server = '', v, targets, hasTarget, busy, act: run, say, fail }: Props = $props();
	const stopSays = $derived(server ? `${STOP_SAYS} From ${server} it passes through ServerDock: that can be long.` : STOP_SAYS);
	/** An action of this volume: the notes of an earlier one no longer belong to what is shown. */
	const act: Props['act'] = (label, work) => {
		notes = [];
		return run(label, work);
	};

	/** The newest "Load files" of this volume (plan 0057), read again with the volume. A database's volume takes a dump instead. */
	let loaded: Load | undefined = $state();
	let loader: LoadDialog | undefined = $state();
	const may = isAdmin();
	const loadable = $derived(may && !preview && !server && !v.database);
	// an unread load keeps what was shown
	const readLoad = (signal?: AbortSignal) =>
		lastLoad(service, v.name, signal).then(
			(l) => {
				// a load that ran when it was last read and is over now is said
				if (l && loaded?.state === 'running' && l.state !== 'running') say(`Updated. ${loadLine(l)}`);
				loaded = l;
			},
			() => {}
		);
	$effect(() => {
		void v;
		if (!loadable) return;
		const c = new AbortController();
		untrack(() => void readLoad(c.signal));
		return () => c.abort();
	});

	const uid = $derived(`vol-${v.name}`);
	const found = $derived((v.spares ?? []).some((s) => s.state === 'found'));
	let panel: 'schedule' | 'copies' | undefined = $state();
	let copies: Copy[] | undefined = $state();
	let queued: number | undefined = $state();
	let notes: string[] = $state([]);
	let confirm: ConfirmDialog | undefined = $state();
	let typed: FormDialog | undefined = $state();

	let cron = $state('');
	let tz = $state('UTC');
	/** Nothing is chosen for the person. */
	let mode = $state('');
	let keep = $state('7');
	let minutes = $state('30');
	let target = $state('0');
	let errors: Record<string, string> = $state({});

	async function show(p: 'schedule' | 'copies') {
		if (panel === p) return void (panel = undefined);
		if (p === 'schedule') {
			cron = v.schedule ?? '';
			tz = v.timezone || 'UTC';
			mode = v.mode ?? (v.database ? 'stop' : '');
			keep = String(v.keep || 7);
			minutes = String(v.max_minutes || 30);
			target = String(v.target_id ?? 0);
			errors = {};
		}
		panel = p;
		await tick();
		document.getElementById(`${uid}-${p}-h`)?.focus();
		if (p === 'copies') await readCopies();
	}
	async function readCopies() {
		copies = undefined;
		try {
			copies = (await runAction<components['schemas']['VolumesBackupsOutput']>('volumes.backups', { service, volume: v.name })).backups;
		} catch (e) {
			panel = undefined;
			await fail(e);
		}
	}

	async function backUp(how: 'stop' | 'live') {
		if (!hasTarget) return say('No backup target is saved, so nothing can be copied.');
		if (how === 'stop') {
			const last = v.last_backup?.mode === 'stop' && v.last_backup.hold_ms ? `Last time it was down ${howLong(v.last_backup.hold_ms)}.` : 'How long that takes is not known yet.';
			if (!(await confirm?.ask({ title: `Stop ${service} and copy ${v.name}?`, lines: [stopSays, last], confirm: 'Stop and back up', danger: true }))) return say('Cancelled. Nothing was changed.');
		}
		const ok = await act('Queuing the copy…', async () => {
			const out = await runAction<components['schemas']['VolumesBackupOutput']>('volumes.backup', { service, volume: v.name, mode: how }, giveUpAfter(30_000));
			return `Copy of ${v.name} queued (job ${out.job}). Choose Refresh to see it.`;
		});
		if (ok && panel === 'copies') await readCopies();
	}

	async function saveSchedule(e: SubmitEvent) {
		e.preventDefault();
		const errs: Record<string, string> = {};
		if (!mode) errs.mode = 'Choose Stop the app or Keep it running.';
		if (!/^\d+$/.test(keep.trim()) || Number(keep) < 1 || Number(keep) > 90) errs.keep = 'A whole number from 1 to 90.';
		if (!/^\d+$/.test(minutes.trim()) || Number(minutes) < 1 || Number(minutes) > 360) errs.minutes = 'A whole number from 1 to 360.';
		errors = errs;
		const first = Object.keys(errs)[0];
		if (first) {
			say('The schedule was not saved. Check what is marked.');
			await tick();
			document.getElementById(first === 'mode' ? `${uid}-mode-stop` : `${uid}-${first}`)?.focus();
			return;
		}
		const input: ActionInput<'volumes.schedule_set'> = { service, volume: v.name, schedule: cron.trim(), timezone: tz.trim() || 'UTC', mode, keep: Number(keep), max_minutes: Number(minutes), target: Number(target) };
		await act('Saving…', async () => {
			await runAction('volumes.schedule_set', input, giveUpAfter(30_000));
			panel = undefined;
			return `Saved. ${input.schedule ? `${v.name} is copied on its schedule.` : `${v.name} is copied by hand only.`}`;
		});
	}

	const accept = (b: Copy) =>
		act('Saving…', async () => {
			await runAction('volumes.accept_copy', { service, backup: b.id }, giveUpAfter(30_000));
			return 'The new size is accepted: old copies are removed again by the retention rule.';
		});

	async function restore(b: Copy) {
		const yes = await confirm?.ask({
			title: `Restore copy ${b.id} of ${v.name}?`,
			lines: [`A new volume is filled from the copy of ${absolute(b.started_at)} and checked. ${service} keeps running on its own volume until you switch.`],
			confirm: 'Restore into a new volume'
		});
		if (!yes) return say('Cancelled. Nothing was changed.');
		await act('Queuing the restore…', async () => {
			const out = await runAction<components['schemas']['VolumesRestoreOutput']>('volumes.restore', { service, backup: b.id }, giveUpAfter(30_000));
			// the status is the server's: it says that the job may still refuse for lack of space
			return `Restore ${out.status} (job ${out.job}). Nothing new is in use: choose Refresh to see the new volume.`;
		});
	}

	async function switchTo(s: Spare) {
		const r = await typed?.ask({
			title: `Switch ${v.name} of ${service}?`,
			lines: [
				`${service} is stopped and started again on the volume of ${absolute(s.since)}. It is down in between.`,
				// for a database the server's own lines say what comes back with that volume
				...(s.early_writes ? [s.early_writes] : []),
				...(s.switch_notes?.length ? s.switch_notes : ['The volume in use now is kept. What was written to it since stays there and is not in the other one.']),
				'Only a signed-in administrator can cancel or repeat a switch.'
			],
			label: `Type ${service} to confirm`,
			value: '',
			confirm: 'Switch',
			match: service,
			invalid: `Type ${service} exactly as shown, then choose Switch.`,
			danger: true
		});
		if (!r?.ok) return say('Cancelled. Nothing was changed.');
		await act('Queuing the switch…', async () => {
			const out = await runAction<components['schemas']['VolumesSwitchOutput']>('volumes.switch', { service, volume: v.name, to: s.id }, giveUpAfter(30_000), service);
			queued = out.deploy;
			notes = noteLines(out.note);
			return `The switch is queued as deploy #${out.deploy}. It has not happened yet: follow that deploy.${notes.length ? ' Read the note below.' : ''}`;
		});
	}

	/** A database's volume that an upgrade or its undo left behind holds another version than the one in use. */
	const otherVersion = (s: Spare) => !!v.database && (s.reason === 'upgrade' || s.reason === 'undo') && s.state === 'kept';

	async function remove(s: Spare) {
		const r = await typed?.ask({
			title: `Delete the volume beside ${v.name}?`,
			lines: [`${spareKind(s)} ${sizeWords(s)}`, ...(s.early_writes ? [s.early_writes] : []), ...(otherVersion(s) ? ['It holds the other version of the database: deleting it ends the way back.'] : []), `The volume of ${absolute(s.since)} and everything in it is deleted. This cannot be undone. The volume in use is not touched.`],
			label: `Type ${service} to confirm`,
			value: '',
			confirm: 'Delete volume',
			match: service,
			invalid: `Type ${service} exactly as shown, then choose Delete volume.`,
			danger: true
		});
		if (!r?.ok) return say('Cancelled. Nothing was deleted.');
		await act('Deleting…', async () => {
			await runAction('volumes.remove_kept', { service, spare: s.id }, giveUpAfter(120_000), service);
			return 'The volume is deleted.';
		});
	}

	const keepCurrent = () =>
		act('Saving…', async () => {
			await runAction('volumes.keep_current', { service, volume: v.name }, giveUpAfter(30_000));
			return `${v.name} stays as it is. What was found is now a kept volume.`;
		});
</script>

<!-- That the app is down is its own fact, whatever became of the copy. -->
{#snippet facts(b: Copy, down = true)}
	{#if down && b.app_down}<p class="urgent"><StatusIcon name="error" /> <strong>Urgent: the app did not answer after a copy stopped it, and has not been seen to answer since.</strong> {b.app_down}</p>{/if}
	{#if b.error}<p><StatusIcon name="error" /> {b.error}</p>{/if}
	{#if b.changed_files}<p>{changedWords(b)}</p>{/if}
{/snippet}

<div class="volume" data-testid="volume">
	<h3>{v.name}</h3>
	<p class="small">At {v.mount_path}{v.database ? ' · the data of a database: copied with stop only; its own backups are usually better' : ''}</p>

	{#if v.app_down}
		<p class="urgent"><StatusIcon name="error" /> <strong>Urgent: the app did not answer after a copy stopped it, and has not been seen to answer since.</strong> {v.app_down}</p>
	{/if}

	{#if found}
		<div role="group" aria-labelledby="{uid}-found">
			<p id="{uid}-found"><StatusIcon name="warn" /> <strong>ServerDock found newer data of this app that its records do not know. Choose which to use.</strong> Until then ordinary deploys of this app are refused.</p>
			<p id="{uid}-keeps">Nothing is deleted: what was found stays as a kept volume.</p>
			<div class="actions"><button type="button" aria-describedby="{uid}-keeps" onclick={keepCurrent} aria-disabled={busy ? 'true' : undefined}>Keep using the present one<span class="sr"> of {v.name}</span></button></div>
		</div>
	{/if}

	{#if v.last_backup}
		<p>Last: {copyWords(v.last_backup)}</p>
		{@render facts(v.last_backup, !v.app_down)}
		{#if v.last_backup.warning}
			<p><StatusIcon name="warn" /> {v.last_backup.warning}</p>
			<div class="actions"><button type="button" onclick={() => accept(v.last_backup!)} aria-disabled={busy ? 'true' : undefined}>Accept the new size<span class="sr"> of {v.name}</span></button></div>
		{/if}
	{:else}
		<p>No copy yet.</p>
	{/if}
	{#if v.last_restore}
		{const r = $derived(v.last_restore)}
		<div data-testid="last-restore">
			<p>{#if r.state === 'failed'}<StatusIcon name="error" /> {/if}{restoreWords(r)}</p>
			{#if r.reason}<p><bdi>{r.reason}</bdi></p>{/if}
			{#if r.state === 'done' && v.spares?.some((s) => s.id === r.spare && s.state === 'ready')}<p>The restored volume is listed below; it is not in use until you switch to it.</p>{/if}
		</div>
	{/if}
	{#if v.size_warning}<p><StatusIcon name="warn" /> {v.size_warning}</p>{/if}
	{#if v.paused}<p><StatusIcon name="error" /> The schedule is paused: {v.paused} Saving the schedule again ends the pause.</p>{/if}
	<p class="small">
		{v.schedule ? `Schedule ${v.schedule} (${v.timezone || 'UTC'}), ${MODE_WORDS[v.mode ?? ''] ?? 'mode not set'}, keeping ${v.keep}.` : 'No schedule.'}{v.next_run ? ` Next: ${absolute(v.next_run)}.` : ''}
	</p>

	{#if preview}
		<p class="hint">A preview is not backed up.</p>
	{:else}
		<div class="actions">
			<button type="button" onclick={() => backUp('stop')} aria-disabled={busy || !hasTarget ? 'true' : undefined}>Back up now, stopping the app<span class="sr"> ({v.name})</span></button>
			{#if !v.database}<button type="button" onclick={() => backUp('live')} aria-disabled={busy || !hasTarget ? 'true' : undefined}>Back up now, keeping it running<span class="sr"> ({v.name})</span></button>{/if}
			<button type="button" aria-expanded={panel === 'schedule'} onclick={() => show('schedule')}>Schedule<span class="sr"> of {v.name}</span></button>
			<button type="button" aria-expanded={panel === 'copies'} onclick={() => show('copies')}>Copies<span class="sr"> of {v.name}</span></button>
		</div>
		{#if !v.database}<p class="hint">Keeping it running: {LIVE_SAYS}</p>{/if}
	{/if}
	{#if loadable}
		<div class="actions"><button type="button" onclick={() => loaded?.state !== 'running' && loader?.open()} aria-disabled={loaded?.state === 'running' ? 'true' : undefined} aria-describedby={loaded?.state === 'running' ? `${uid}-load` : undefined}>Load files<span class="sr"> into {v.name}</span></button></div>
		{#if loaded}<LoadStatus load={loaded} id="{uid}-load" />{/if}
	{/if}

	{#if panel === 'schedule'}
		<form onsubmit={saveSchedule} novalidate>
			<h4 id="{uid}-schedule-h" tabindex="-1">Schedule of {v.name}</h4>
			<Field id="{uid}-cron" label="Schedule (cron)" bind:value={cron} hint="Five fields or @daily. Empty: copies by hand only." autocomplete="off" />
			<Field id="{uid}-tz" label="Timezone" bind:value={tz} hint="An IANA name, for example UTC or Europe/Berlin." autocomplete="off" />
			<fieldset>
				<legend>While it is copied</legend>
				<label class="opt"><input id="{uid}-mode-stop" type="radio" name="{uid}-mode" value="stop" bind:group={mode} aria-describedby="{uid}-stop-says{errors.mode ? ` ${uid}-mode-error` : ''}" /> Stop the app</label>
				<p id="{uid}-stop-says" class="hint">{stopSays}</p>
				{#if !v.database}
					<label class="opt"><input type="radio" name="{uid}-mode" value="live" bind:group={mode} aria-describedby="{uid}-live-says" /> Keep it running</label>
					<p id="{uid}-live-says" class="hint">{LIVE_SAYS}</p>
				{/if}
				{#if errors.mode}<p id="{uid}-mode-error" class="error">{errors.mode}</p>{/if}
			</fieldset>
			<Field id="{uid}-keep" label="Copies to keep" bind:value={keep} error={errors.keep} inputmode="numeric" autocomplete="off" />
			<Field id="{uid}-minutes" label="Longest stop in minutes" bind:value={minutes} error={errors.minutes} inputmode="numeric" hint="A copy that takes longer is given up and the app starts again." autocomplete="off" />
			{#if targets.length > 1}<TargetSelect id="{uid}-target" bind:value={target} {targets} keep={Number(keep) || undefined} />{/if}
			<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save schedule</button></div>
		</form>
	{/if}

	{#if panel === 'copies'}
		<h4 id="{uid}-copies-h" tabindex="-1">Copies of {v.name}</h4>
		{#if !copies}
			<p class="note">Reading the copies…</p>
		{:else if !copies.length}
			<p>No copy yet.</p>
		{:else}
			<ul role="list">
				{#each copies as b (b.id)}
					<li>
						{copyWords(b)}
						<div class="small">{@render facts(b)}</div>
						{#if b.warning}<p class="small"><StatusIcon name="warn" /> {b.warning}</p>{/if}
						{#if b.state === 'verified'}
							<div class="actions"><button type="button" onclick={() => restore(b)} aria-disabled={busy ? 'true' : undefined}>Restore into a new volume<span class="sr"> from copy {b.id} of {v.name}</span></button></div>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	{/if}

	{#if v.spares?.length}
		<h4>Volumes beside {v.name}</h4>
		<ul role="list">
			{#each v.spares as s (s.id)}
				<li data-testid="spare">
					<p><strong>{SPARE_STATE[s.state] ?? s.state}</strong>, since {absolute(s.since)}. {spareWhy(s)}{#if ['ready', 'kept', 'found'].includes(s.state)}{' '}{sizeWords(s)}{/if}</p>
					{#if s.early_writes}<p><StatusIcon name="warn" /> <bdi>{s.early_writes}</bdi></p>{/if}
					{#if otherVersion(s)}<p class="hint">It holds the other version of the database: to use it, go to that version on <a href="/databases/{service}">the database’s page</a>.</p>{/if}
					<div class="actions">
						{#if !otherVersion(s) && ['ready', 'kept', 'found'].includes(s.state)}
							<button type="button" onclick={() => switchTo(s)} aria-disabled={busy ? 'true' : undefined}>Switch to it<span class="sr"> ({v.name}, volume {s.id})</span></button>
						{/if}
						{#if s.state === 'ready' || s.state === 'kept'}
							<button type="button" onclick={() => remove(s)} aria-disabled={busy ? 'true' : undefined}>Delete<span class="sr"> volume {s.id} of {v.name}. {spareKind(s)}</span></button>
						{/if}
					</div>
				</li>
			{/each}
		</ul>
	{/if}
	{#if queued}<p><a href="/services/{service}/deploys/{queued}">Follow deploy #{queued}</a></p>{/if}
	{#if notes.length}<ul role="list" aria-label="Notes on the switch">{#each notes as n, i (i)}<li><bdi>{n}</bdi></li>{/each}</ul>{/if}
</div>

<ConfirmDialog bind:this={confirm} />
<FormDialog bind:this={typed} />
{#if loadable}<LoadDialog bind:this={loader} {service} volume={v.name} onqueued={(m) => (say(m), void readLoad())} oncancelled={say} />{/if}

<style>
	/* volume names, paths and server texts may have nowhere to break */
	.volume {
		overflow-wrap: anywhere;
		border-top: 1px solid var(--line);
		padding-top: 0.75rem;
		margin-top: 0.75rem;
	}
	h3,
	h4 {
		margin: 0 0 0.25rem;
		font-size: 1rem;
	}
	h4 {
		margin-top: 1rem;
		font-size: 0.9375rem;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		border-top: 1px solid var(--line);
		padding: 0.5rem 0;
	}
	fieldset {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
		min-inline-size: 0;
	}
	legend {
		font-weight: 600;
		padding: 0;
	}
	.opt {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.opt input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	/* long button labels wrap instead of widening the page */
	.actions button {
		max-width: 100%;
		white-space: normal;
	}
</style>
