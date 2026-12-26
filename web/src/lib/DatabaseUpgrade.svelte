<script lang="ts">
	// Upgrading a database to the next major version, and going back (plan 0042, D). Nothing is assumed: the check is asked
	// for, a change is said as queued, and the deploy it queues tells how it went.
	import { tick } from 'svelte';
	import { ApiError, Cancelled, changedSince, giveUpAfter, runAction, unknownOutcome, withStepUp } from './api';
	import type { components } from './api-types';
	import Card from './Card.svelte';
	import { engineLabel, type Database } from './databases';
	import { focusStatus } from './focus';
	import FormDialog from './FormDialog.svelte';
	import { isAdmin } from './me.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { absolute } from './time';
	import { noteLines } from './upgrades';

	type Check = components['schemas']['DatabasesUpgradeCheckOutput'];
	type Queued = components['schemas']['DatabasesUpgradeOutput'];
	type Props = {
		db: Database;
		/** A status line of the page; '' clears it. */
		onstatus: (s: string) => void;
		onalert: (s: string, links?: { id: string; text: string }[]) => Promise<void>;
		/** Words for the authenticator dialog. */
		onstep: (why: string, verb: string) => void;
		/** Reads the database again. */
		onchanged: () => Promise<void>;
	};
	let { db, onstatus, onalert, onstep, onchanged }: Props = $props();

	let check: Check | undefined = $state();
	/** By position in check.losses: nothing is ticked for the person. */
	let ticked: boolean[] = $state([]);
	let skipTry = $state(false);
	let errors: { losses?: string; skip?: string } = $state({});
	let queued: number | undefined = $state();
	/** What the last answer said beside its result: lines of the server, any number of them, shown by the action they belong to. */
	let notes: string[] = $state([]);
	let notesOf: 'try' | 'change' = $state('try');
	const read = () => (notes.length ? ' Read the notes below.' : '');
	/** The result of a check, which takes the focus. */
	let result: HTMLHeadingElement | undefined = $state();
	let busy = $state(false);
	let dialog: FormDialog | undefined = $state();

	const ref = $derived(db.service);
	const from = $derived(db.version ? `version ${db.version}` : 'the present version');
	/** A check that was read before this upgrade began or ended no longer says anything. */
	const going = $derived(db.upgrade);
	const failedTry = (state: string) => (state === 'not_run' ? 'did not run' : 'failed');
	// what the server says next is the truth: what this page queued or checked before is dropped
	$effect(() => {
		void db;
		queued = undefined;
		if (db.upgrade) check = undefined;
	});

	/** One action at a time; what was typed or ticked stays when it fails. The status is said; `to` takes the focus. */
	async function act(label: string, run: () => Promise<string>, unknown: string, to: () => Promise<unknown> = focusStatus) {
		if (busy) return onstatus('Another upgrade action is running. Try again when it ends.');
		busy = true;
		notes = [];
		onstatus(label);
		try {
			onstatus(await run());
			await to();
		} catch (e) {
			if (e instanceof Cancelled) return onstatus('Cancelled. Nothing was changed.');
			if (!(e instanceof ApiError)) throw e;
			await onalert(e.code === 'network' ? unknownOutcome(unknown) : e.message);
		} finally {
			busy = false;
		}
	}

	const runCheck = () =>
		act(
			'Checking. This can take a minute.',
			async () => {
				check = undefined;
				const out = await runAction<Check>('databases.upgrade_check', { service: ref }, giveUpAfter(90_000));
				check = out;
				ticked = out.losses.map(() => false);
				skipTry = false;
				errors = {};
				if (out.problems.length) return `Checked: an upgrade is not possible yet, for ${out.problems.length === 1 ? '1 reason' : `${out.problems.length} reasons`} listed below.`;
				return `Checked: an upgrade is possible. ${out.losses.length ? `${out.losses.length === 1 ? '1 thing' : `${out.losses.length} things`} will not come along.` : 'Nothing is listed as left behind.'}`;
			},
			'run the check again',
			async () => {
				await tick();
				result?.focus();
				result?.scrollIntoView({ block: 'nearest' });
			}
		);

	const runTry = () =>
		act(
			'Queuing the try…',
			async () => {
				const out = await runAction<components['schemas']['DatabasesUpgradeTryOutput']>('databases.upgrade_try', { service: ref }, giveUpAfter(30_000));
				notesOf = 'try';
				notes = noteLines(out.note);
				return `Try queued (job ${out.job}). The live database is not touched. Choose Check again to see how it went: a large database takes long.${read()}`;
			},
			'choose Check again and look at the try before trying again'
		);

	async function upgrade(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !check) return onstatus('Another upgrade action is running. Try again when it ends.');
		const c = check;
		const errs: typeof errors = {};
		if (c.losses.some((_, i) => !ticked[i])) errs.losses = 'Tick every line to accept that it will not come along.';
		if (!c.tried_at && !skipTry) errs.skip = 'No try has passed: try it first, or tick Upgrade without a try.';
		errors = errs;
		const links = [
			...(errs.losses ? [{ id: `up-loss-${c.losses.findIndex((_, i) => !ticked[i])}`, text: errs.losses }] : []),
			...(errs.skip ? [{ id: 'up-skip', text: errs.skip }] : [])
		];
		if (links.length) return onalert('The upgrade was not started.', links);
		const r = await dialog?.ask({
			title: `Upgrade ${ref} to version ${c.to}?`,
			lines: [
				...c.facts,
				c.tried_at ? `A try of version ${c.to} passed on ${absolute(c.tried_at)}.` : `No try of version ${c.to} has passed in the last 7 days. Whether it works, and how long it takes, is not known.`,
				...(c.losses.length ? [`${c.losses.length === 1 ? 'The 1 thing' : `The ${c.losses.length} things`} you ticked will not come along.`] : []),
				'Your next step is a fresh authenticator code.'
			],
			label: `Type ${ref} to confirm`,
			value: '',
			confirm: `Upgrade to version ${c.to}`,
			match: ref,
			invalid: `Type ${ref} exactly as shown, then choose Upgrade to version ${c.to}.`,
			danger: true
		});
		if (!r?.ok) return onstatus('Cancelled. Nothing was changed.');
		onstep(`to upgrade ${ref}`, 'Upgrade');
		await act(
			'Queuing the upgrade…',
			async () => {
				const out = await withStepUp(() => runAction<Queued>('databases.upgrade', { service: ref, skip_try: !c.tried_at && skipTry, accept: c.losses }, giveUpAfter(30_000), ref));
				queued = out.deploy;
				check = undefined;
				notesOf = 'change';
				notes = noteLines(out.note);
				return `The upgrade is queued as deploy #${out.deploy}. It has not happened yet: follow that deploy. The database is down while it runs.${read()}`;
			},
			'look at the deploys on the service page before trying again'
		);
	}

	async function undo(why?: string) {
		if (busy) return onstatus('Another upgrade action is running. Try again when it ends.');
		if (queued) return onstatus(`Deploy #${queued} is queued already: follow that deploy.`);
		const to = db.undo_to;
		const r = await dialog?.ask({
			title: `Go to version ${to} of ${ref}?`,
			lines: [...(why ? [why] : []), ...(db.undo_notes ?? []), 'No backup is made first. The database is down while it changes over. Your next step is a fresh authenticator code.'],
			label: `Type ${ref} to confirm`,
			value: '',
			confirm: `Go to version ${to}`,
			match: ref,
			invalid: `Type ${ref} exactly as shown, then choose Go to version ${to}.`,
			danger: true
		});
		if (!r?.ok) return onstatus('Cancelled. Nothing was changed.');
		onstep(`to change the version of ${ref}`, `Go to version ${to}`);
		let stale = '';
		await act(
			'Queuing the change of version…',
			async () => {
				const out = await withStepUp(() => runAction<components['schemas']['DatabasesUpgradeUndoOutput']>('databases.upgrade_undo', { service: ref, to }, giveUpAfter(30_000), ref)).catch((e) => {
					stale = changedSince(e);
					throw e;
				});
				queued = out.deploy;
				check = undefined;
				notesOf = 'change';
				notes = noteLines(out.note);
				return `The change to version ${out.to} is queued as deploy #${out.deploy}. It has not happened yet: follow that deploy.${read()}`;
			},
			'look at the deploys on the service page before trying again'
		);
		if (!stale) return;
		await onchanged();
		await tick();
		if (db.undo_to) await undo(stale);
	}
</script>

{#snippet said(title: string)}
	{#if notes.length}
		<h3>{title}</h3>
		<ul role="list" aria-label={title}>{#each notes as n, i (i)}<li><bdi>{n}</bdi></li>{/each}</ul>
	{/if}
{/snippet}

<!-- unlabelled: a description or a name taken from a labelled list would be its label only -->
{#snippet lines(list: string[], id?: string)}
	<ul {id}>{#each list as l, i (i)}<li><bdi>{l}</bdi></li>{/each}</ul>
{/snippet}

<Card id="upgrade" title="Version" testid="upgrade">
	<div class="upgrade">
		<p>{engineLabel(db.engine)}, {from} now.{db.upgrade_to ? ` Version ${db.upgrade_to} is offered.` : ''}</p>

		{#if going}
			<p><StatusIcon name="warn" /> {going.kind === 'undo' ? 'Going' : 'An upgrade'} to version {going.version} {going.state === 'running' ? 'is running: the database is down until it ends.' : 'is waiting to start: the database goes down when it does.'} <a href="/services/{ref}/deploys/{going.deploy}">Follow deploy #{going.deploy}</a>. Choose Refresh to see how it stands.</p>
		{/if}
		{#if db.try_failed && (!check || check.problems.length)}
			<p><StatusIcon name="error" /> The last try of version {db.try_failed.version} {failedTry(db.try_failed.state)} {absolute(db.try_failed.finished_at)}: <bdi>{db.try_failed.detail}</bdi></p>
		{/if}

		{#if !isAdmin()}
			<p>Upgrading to another version, and going back, need a signed-in administrator. An API token cannot do it either.</p>
		{:else}
			{#if db.upgrade_to}
				<div class="actions">
					<button type="button" onclick={runCheck} aria-disabled={busy ? 'true' : undefined}>{check ? 'Check again' : 'Check what an upgrade would do'}</button>
				</div>

				{#if check?.problems.length}
					<h3 bind:this={result} tabindex="-1">An upgrade is not possible yet</h3>
					<ul class="plain" role="list">
						{#each check.problems as p, i (i)}
							<li><StatusIcon name="error" /> <bdi>{p}</bdi></li>
						{/each}
					</ul>
				{:else if check}
					<h3 bind:this={result} tabindex="-1">An upgrade is possible</h3>
					{#if check.notes?.length}<p>What the check could not find out:</p>
						{@render lines(check.notes)}{/if}
					{#if check.try?.state === 'running'}
						<p>A try of version {check.to} is running since {absolute(check.try.started_at)}. Choose Check again to see how it ends.</p>
					{:else if check.try && check.try.state !== 'passed'}
						<p><StatusIcon name="error" /> The last try of version {check.to} {failedTry(check.try.state)} {absolute(check.try.finished_at)}: <bdi>{check.try.detail}</bdi></p>
					{/if}
					<p>{check.tried_at ? `A try of version ${check.to} passed on ${absolute(check.tried_at)}.` : `No try of version ${check.to} has passed in the last 7 days.`} A try restores the newest backup into version {check.to} beside the live database, with no downtime.</p>
					<div class="actions"><button type="button" onclick={runTry} aria-disabled={busy ? 'true' : undefined}>{check.tried_at ? 'Try it again' : 'Try it (no downtime)'}</button></div>
					{#if notesOf === 'try'}{@render said('Notes on the try')}{/if}

					<form onsubmit={upgrade} novalidate>
						{#if check.losses.length}
							<fieldset aria-describedby={errors.losses ? 'up-loss-error' : undefined}>
								<legend>These will not come along. Tick each one to accept that.</legend>
								{#each check.losses as l, i (i)}
									<label class="opt"><input id="up-loss-{i}" type="checkbox" bind:checked={ticked[i]} aria-invalid={errors.losses && !ticked[i] ? 'true' : undefined} /> <span><bdi>{l}</bdi></span></label>
								{/each}
								{#if errors.losses}<p id="up-loss-error" class="error">{errors.losses}</p>{/if}
							</fieldset>
						{/if}
						{#if !check.tried_at}
							<label class="opt"><input id="up-skip" type="checkbox" bind:checked={skipTry} aria-describedby="up-skip-hint{errors.skip ? ' up-skip-error' : ''}" aria-invalid={errors.skip ? 'true' : undefined} /> <span>Upgrade without a try</span></label>
							<p id="up-skip-hint" class="hint">Not recommended: a try shows whether version {check.to} can take this database, without stopping it.</p>
							{#if errors.skip}<p id="up-skip-error" class="error">{errors.skip}</p>{/if}
						{/if}
						{@render lines(check.facts, 'up-says')}
						<div class="actions"><button type="submit" class="primary" aria-describedby="up-says" aria-disabled={busy ? 'true' : undefined}>Upgrade to version {check.to}</button></div>
					</form>
				{/if}
			{/if}

			{#if db.undo_to}
				<h3>The way back</h3>
				<p>The volume of version {db.undo_to} is kept.</p>
				{@render lines(db.undo_notes ?? [], 'up-since')}
				<p id="up-first" class="hint">No backup is made first.</p>
				<div class="actions"><button type="button" onclick={() => undo()} aria-describedby="up-since up-first" aria-disabled={busy || queued ? 'true' : undefined}>Go to version {db.undo_to}</button></div>
			{/if}
		{/if}

		{#if queued}<p><a href="/services/{ref}/deploys/{queued}">Follow deploy #{queued}</a></p>{/if}
		{#if notesOf === 'change'}{@render said('Notes on the change of version')}{/if}
	</div>
</Card>

<FormDialog bind:this={dialog} />

<style>
	/* names from inside the database have nowhere to break */
	.upgrade {
		overflow-wrap: anywhere;
	}
	h3 {
		font-size: 1rem;
		margin: 1rem 0 0.25rem;
	}
	ul {
		padding-left: 1.25rem;
	}
	ul.plain {
		padding: 0;
		list-style: none;
	}
	li {
		padding: 0.25rem 0;
	}
	fieldset {
		border: 0;
		margin: 0.75rem 0;
		padding: 0;
		min-inline-size: 0;
	}
	legend {
		font-weight: 600;
		padding: 0;
	}
	/* a long line of the server wraps: the box stays beside its first line */
	.opt {
		display: flex;
		align-items: flex-start;
		gap: 0.5rem;
		min-height: var(--target);
		padding: 0.625rem 0;
	}
	.opt input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0.125rem 0 0;
	}
	h3:focus {
		outline: none;
	}
	.opt span {
		min-width: 0;
	}
</style>
