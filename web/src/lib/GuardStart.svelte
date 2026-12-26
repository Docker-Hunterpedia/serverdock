<script lang="ts">
	// "Turn on protection": the usual first settings for one app, said in words before anything is saved. Only what is off
	// is switched on: what somebody set before stays as it is.
	import Dialog from './Dialog.svelte';
	import { ApiError, Cancelled, unknownOutcome } from './api';
	import { getGuard, guardChange, lost, toForm, toSettings, type Form } from './guard';

	let { onsaved, onfail }: { onsaved: (message: string) => Promise<void>; onfail: (message: string) => void } = $props();
	let dialog: Dialog | undefined = $state();
	let service = $state('');
	let busy = $state(false);
	let error = $state('');
	type Key = 'probes' | 'bans' | 'limit' | 'log';
	const PARTS: { key: Key; title: string; text: string }[] = [
		{ key: 'probes', title: 'Block scanners', text: 'Refuses paths that only scanners ask for, such as /.env and /wp-login.php.' },
		{ key: 'bans', title: 'Ban addresses that keep scanning', text: '15 minutes the first time, longer each time after that.' },
		{ key: 'limit', title: 'Limit each visitor to 600 requests a minute', text: 'Starts at once. Leave it off if a proxy of your own stands in front of this server: all visitors would count as one.' },
		{ key: 'log', title: 'Log errors and refused requests', text: 'Shows who was refused and why, on the Requests tab. It keeps visitor addresses for 7 days.' }
	];
	let on: Record<Key, boolean> = $state({ probes: true, bans: true, limit: true, log: true });

	export function open(s: string) {
		service = s;
		error = '';
		on = { probes: true, bans: true, limit: true, log: true };
		dialog?.open();
	}

	async function start(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		error = '';
		if (!Object.values(on).some(Boolean)) return void (error = 'Choose at least one.');
		busy = true;
		try {
			const g = await getGuard(service);
			const f: Form = toForm(g.settings!);
			if (on.probes && f.probes === 'off') f.probes = 'on';
			if (on.bans && f.bans === 'off') f.bans = 'on';
			if (on.limit && !f.visitor_per_min) f.visitor_per_min = '600';
			if (on.log && f.log_mode === 'off') f.log_mode = 'errors';
			const settings = toSettings(f);
			if ('field' in settings) return void (error = settings.error);
			const out = await guardChange<{ notice?: string }>('guard.set', { service, version: g.version, settings }, `to turn on the protection of ${service}`, 'Turn on');
			dialog?.close();
			await onsaved(`The protection of ${service} was saved. The list shows what its server confirmed.${out.notice ? ` ${out.notice}` : ''}`);
		} catch (err) {
			if (err instanceof Cancelled) error = 'Cancelled. Nothing was changed.';
			else if (!(err instanceof ApiError)) throw err;
			else if (err.status === 401 || lost(err)) {
				dialog?.close();
				await onsaved('');
				onfail(lost(err) ? unknownOutcome('look at the state shown before pressing again') : err.message);
			} else error = `Nothing was saved: ${err.message}`;
		} finally {
			busy = false;
		}
	}
</script>

<Dialog bind:this={dialog} title="Turn on protection for {service}" describedby="gs-lead">
	<form novalidate onsubmit={start}>
		<p id="gs-lead">Good settings to start with. For the first 24 hours scanners and bans are only counted, so you can see what would be refused. Then they are refused.</p>
		<div class="parts">
			{#each PARTS as p (p.key)}
				<label for="gs-{p.key}"><input type="checkbox" id="gs-{p.key}" bind:checked={on[p.key]} aria-describedby="gs-{p.key}-d" /><b>{p.title}</b><span id="gs-{p.key}-d">{p.text}</span></label>
			{/each}
		</div>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Turning on…' : 'Turn on protection'}</button>
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.parts {
		display: grid;
		gap: 0.5rem;
	}
	label {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 0 0.75rem;
		padding: 0.75rem 0.875rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
	}
	label:hover {
		border-color: var(--field);
	}
	input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
		accent-color: var(--text);
	}
	b {
		font-weight: 600;
	}
	span {
		grid-column: 2;
		color: var(--muted);
		font-size: 0.8125rem;
	}
</style>
