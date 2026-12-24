<script lang="ts">
	// The connection pooler of a Postgres database (plan 0042, E). What runs is asked, never assumed: each read asks the database,
	// so it is read when the page loads, on Refresh and after a change, never on a timer.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, unknownOutcome, withStepUp, type ActionInput } from './api';
	import type { components } from './api-types';
	import Card from './Card.svelte';
	import Field from './Field.svelte';
	import { focusStatus } from './focus';
	import FormDialog from './FormDialog.svelte';
	import StatusIcon from './StatusIcon.svelte';

	// pooled_holders: the services that hold the pooled address
	type Pooler = components['schemas']['DatabasesPoolerGetOutput'] & { pooled_holders?: string[] };
	type Runtime = components['schemas']['ServicesRuntimeOutput'];
	type Props = {
		database: string;
		/** A status line of the page; '' clears it. */
		onstatus: (s: string) => void;
		onalert: (s: string, links?: { id: string; text: string }[]) => Promise<void>;
		/** Words for the authenticator dialog. */
		onstep: (why: string, verb: string) => void;
	};
	let { database, onstatus, onalert, onstep }: Props = $props();

	let info: Pooler | undefined = $state();
	/** What the pooler's container does now; undefined: not known. */
	let running: string | undefined = $state();
	let failed = $state(false);
	let mode = $state('transaction');
	let clients = $state('200');
	let size = $state('10');
	let errors: { clients?: string; size?: string } = $state({});
	let busy = $state(false);
	let dialog: FormDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	export async function load(): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<Pooler>('databases.pooler_get', { service: database }, c.signal);
			if (c !== ctrl) return false;
			let now: string | undefined;
			if (out.pooler) {
				now = await runAction<Runtime>('services.runtime', { service: out.pooler }, c.signal).then(
					(r) => {
						const live = r.containers.find((x) => x.role === 'live');
						return !live ? 'Not running' : live.state === 'running' ? 'Running' : `Not running (the container is ${live.state})`;
					},
					() => undefined
				);
				if (c !== ctrl) return false;
			}
			info = out;
			running = now;
			failed = false;
			if (out.present && !busy) {
				mode = out.mode ?? mode;
				clients = String(out.max_clients ?? clients);
				size = String(out.pool_size ?? size);
			}
			return true;
		} catch {
			if (c !== ctrl) return false;
			// what was read before may no longer be true
			info = undefined;
			failed = true;
			return false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	const PASSWORD: Record<string, string> = {
		current: 'The pooler has the database’s current password.',
		old: 'The password was changed and the pooler has not taken it over: the old password still signs in through it. Choose Update pooler.',
		missing: 'No pooler with a password is running.',
		unchecked: 'Whether the pooler has the current password could not be checked.'
	};
	const names = (list: string[]) => list.join(', ');

	async function change(why: string, verb: string, run: () => Promise<string>) {
		if (busy) return onstatus('Another pooler action is running. Try again when it ends.');
		busy = true;
		onstep(why, verb);
		onstatus('Sending…');
		try {
			const done = await withStepUp(run);
			busy = false;
			const read = await load();
			onstatus(read ? done : `${done} The pooler could not be read again: choose Refresh.`);
			await focusStatus();
		} catch (e) {
			// busy stays until the end: the reload must not put the saved settings over what was typed
			if (e instanceof Cancelled) return onstatus('Cancelled. Nothing was changed.');
			if (!(e instanceof ApiError)) throw e;
			await load();
			await onalert(e.code === 'network' ? unknownOutcome('choose Refresh and look at the pooler before trying again') : e.message);
		} finally {
			busy = false;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return onstatus('Another pooler action is running. Try again when it ends.');
		const errs: typeof errors = {};
		if (!/^\d+$/.test(clients.trim()) || Number(clients) < 10 || Number(clients) > 2000) errs.clients = 'A whole number from 10 to 2000.';
		if (!/^\d+$/.test(size.trim()) || Number(size) < 1 || Number(size) > 50) errs.size = 'A whole number from 1 to 50.';
		errors = errs;
		const links = [
			...(errs.clients ? [{ id: 'pl-clients', text: `Client connections: ${errs.clients}` }] : []),
			...(errs.size ? [{ id: 'pl-size', text: `Connections to Postgres: ${errs.size}` }] : [])
		];
		if (links.length) return onalert('The pooler was not changed. Check the fields marked below.', links);
		const input: ActionInput<'databases.pooler_set'> = { service: database, mode, max_clients: Number(clients), pool_size: Number(size) };
		const add = !info?.present;
		await change(add ? `to add a pooler to ${database}` : `to update the pooler of ${database}`, add ? 'Add pooler' : 'Update pooler', async () => {
			const out = await runAction<components['schemas']['DatabasesPoolerSetOutput']>('databases.pooler_set', input, giveUpAfter(120_000));
			return `${out.notice} (job ${out.job}) Choose Refresh to see whether it runs.`;
		});
	}

	async function remove() {
		if (busy) return onstatus('Another pooler action is running. Try again when it ends.');
		const apps = info?.pooled_holders;
		const r = await dialog?.ask({
			title: `Remove the pooler of ${database}?`,
			lines: [
				!apps
					? 'Which services hold the pooled address could not be checked. Any app that uses it loses its database connection.'
					: apps.length
					? `These services hold the pooled address and lose their database connection: ${names(apps)}. Change their variables to the direct address.`
					: 'No service of this project holds the pooled address. An app that has it written elsewhere still loses its connection.',
				'The database and its data are not touched. Your next step is a fresh authenticator code.'
			],
			label: `Type ${database} to confirm`,
			value: '',
			confirm: 'Remove pooler',
			match: database,
			invalid: `Type ${database} exactly as shown, then choose Remove pooler.`,
			danger: true
		});
		if (!r?.ok) return onstatus('Cancelled. Nothing was removed.');
		await change(`to remove the pooler of ${database}`, 'Remove pooler', async () => {
			const out = await runAction<components['schemas']['DatabasesPoolerRemoveOutput'] & { pooled_holders?: string[] }>('databases.pooler_remove', { service: database }, giveUpAfter(60_000), database);
			const left = out.pooled_holders?.length ? ` These services still hold its address: ${names(out.pooled_holders)}.` : '';
			return `The pooler’s removal is queued (job ${out.job}). Choose Refresh to see whether it is gone.${left}`;
		});
	}
</script>

<Card id="pooler" title="Connection pooler" testid="pooler">
	<div class="pooler">
		{#if failed}
			<p class="note">◌ Unknown: the pooler could not be read. Choose Refresh to try again.</p>
		{:else if !info}
			<p class="note">Reading the pooler…</p>
		{:else}
			{#if info.present}
				<dl class="kv">
					<dt>State</dt>
					<dd>{running ?? '◌ Unknown: it could not be read.'} <a href="/services/{info.pooler}">Its service page</a></dd>
					<dt>Password</dt>
					<dd>{#if info.password_state === 'old'}<StatusIcon name="warn" /> {/if}{PASSWORD[info.password_state ?? ''] ?? '◌ Unknown'}</dd>
					<dt>Direct address</dt>
					<dd><code>{info.direct_url}</code><br />For migrations, and for what does not work through a pooler.</dd>
					<dt>Pooled address</dt>
					<dd><code>{info.pooled_url}</code><br />For apps that open many connections. Only the host differs.</dd>
				</dl>
				{#if !info.applied}<p><StatusIcon name="warn" /> The saved settings are not what runs: the pooler’s deploy has not succeeded.</p>{/if}
				{#if info.update_available}<p><StatusIcon name="warn" /> An update of the pooler is available: choose Update pooler.</p>{/if}
				{#if info.pooled_holders?.length}<p>Using the pooled address: {names(info.pooled_holders)}.</p>{/if}
			{:else}
				<p>Off. A pooler (PgBouncer) lets many client connections share a few connections to Postgres. It is a second small service (64 MB) in the same project.</p>
			{/if}
			{#if info.direct_holders.length}<p>Using the direct address: {names(info.direct_holders)}. ServerDock changes no app’s variables.</p>{/if}
			<form onsubmit={save} novalidate>
				<div class="field">
					<label for="pl-mode">Pool mode</label>
					<select id="pl-mode" bind:value={mode} aria-describedby="pl-mode-hint">
						<option value="transaction">Transaction</option>
						<option value="session">Session</option>
					</select>
					<p id="pl-mode-hint" class="hint">In transaction mode, LISTEN, session SET, session advisory locks and temporary tables do not work; prepared statements do. Use session mode or the direct address for them.</p>
				</div>
				<Field id="pl-clients" label="Client connections" bind:value={clients} error={errors.clients} inputmode="numeric" hint="10 to 2000 connections from apps." autocomplete="off" />
				<Field id="pl-size" label="Connections to Postgres" bind:value={size} error={errors.size} inputmode="numeric" hint="1 to 50, at most a third of the database’s max_connections." autocomplete="off" />
				<p class="hint">It signs in to the database with the current password first, then deploys the pooler. Your next step is a fresh authenticator code.</p>
				<div class="actions">
					<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{info.present ? 'Update pooler' : 'Add pooler'}</button>
					{#if info.present}<button type="button" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Remove pooler</button>{/if}
				</div>
			</form>
		{/if}
	</div>
</Card>

<FormDialog bind:this={dialog} />

<style>
	/* addresses and service names have nowhere to break */
	.pooler {
		overflow-wrap: anywhere;
	}
	select {
		max-width: 100%;
	}
</style>
