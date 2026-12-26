<script lang="ts">
	// The way back of a switched move (plan 0046): what would be left behind is read first, each
	// tick the server asks for is answered, and the app's name is typed.
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from './Alerts.svelte';
	import { ApiError, Cancelled, setStepUpHandler } from './api';
	import Card from './Card.svelte';
	import FormDialog from './FormDialog.svelte';
	import { COVERED, coveredText, goBack, planBack, serverWord, type BackPlan } from './moves';
	import MoveDomains from './MoveDomains.svelte';
	import { mutationMessage } from './services';
	import StepUpDialog from './StepUpDialog.svelte';

	let { move, service, started }: { move: number; service: string; started: (move: number, notice: string) => void | Promise<void> } = $props();

	let plan: BackPlan | undefined = $state();
	let accepted: Record<string, boolean> = $state({});
	let reading = $state(false);
	let busy = $state(false);
	let status = $state('');
	let alert: string | null = $state(null);
	let changed = $state('');
	let changedNote: HTMLElement | undefined = $state();
	let tickError = $state('');
	let alerts: Alerts | undefined = $state();
	let dialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	const ctrl = new AbortController();

	onMount(() => setStepUpHandler(() => stepUp!.ask(`to give ${plan?.service ?? service} back`, 'Go back')));
	beforeNavigate(() => dialog?.close());
	onDestroy(() => {
		ctrl.abort();
		setStepUpHandler(undefined);
		dialog?.close();
	});

	async function fail(e: unknown, prefix: string) {
		status = '';
		if (e instanceof Cancelled) {
			status = 'Cancelled. Nothing was changed.';
			return;
		}
		if (!(e instanceof ApiError)) throw e;
		const msg = await mutationMessage(e);
		if (msg === undefined) return;
		alert = e.code === 'network' ? 'The connection was lost. Going back may or may not have started: use Refresh to see.' : `${prefix}${msg}`;
		await tick();
		alerts?.focus();
	}

	/** Reads what going back would do. Until it is here nothing can be confirmed. */
	async function read() {
		if (reading) return;
		reading = true;
		plan = undefined;
		accepted = {};
		tickError = '';
		alert = null;
		status = 'Working out what going back would do…';
		try {
			const out = await planBack(service, ctrl.signal);
			// The server picks the move by the app: an answer about another one is not this page's.
			if (out.move && out.move !== move) {
				status = '';
				alert = `No plan: the answer is about move #${out.move}, not this one.`;
				await tick();
				alerts?.focus();
				return;
			}
			plan = out;
			status = plan.ready ? 'The plan is below. Nothing was changed.' : 'The plan is below: something blocks going back. Nothing was changed.';
		} catch (e) {
			// Leaving the page ends the read.
			if (ctrl.signal.aborted) return;
			await fail(e, 'No plan: ');
		} finally {
			reading = false;
		}
	}

	async function ask() {
		if (busy) return;
		changed = '';
		await read();
	}

	async function go() {
		if (busy || !plan?.service) return;
		// What the question is about and what is sent, fixed here.
		const shown = plan;
		const covered = shown.covered_names ?? [];
		if (shown.ticks.some((t) => !accepted[t.key]) || (covered.length && !accepted[COVERED])) {
			tickError = '';
			await tick();
			tickError = 'Tick each point under "Say yes to these" first.';
			document.querySelector<HTMLInputElement>('[data-back-tick]:not(:checked)')?.focus();
			return;
		}
		tickError = '';
		const sent = { service: shown.service!, plan: shown.plan, accept: shown.ticks.map((t) => t.key), ...(covered.length ? { accept_names: covered } : {}) };
		const asked = await dialog?.ask({
			title: `Give ${sent.service} back to ${serverWord(shown.to ?? '')}?`,
			lines: [`The old version is started on ${serverWord(shown.to ?? '')} on the data it kept, and takes the traffic back when it is healthy.`, ...shown.notes, 'This needs a fresh two-factor code.'],
			label: `Type ${sent.service} to confirm`,
			value: '',
			match: sent.service,
			invalid: `Type ${sent.service} exactly.`,
			confirm: 'Go back',
			danger: true
		});
		if (!asked?.ok) {
			status = 'Cancelled. Nothing was changed.';
			return;
		}
		busy = true;
		alert = null;
		status = 'Asking to go back…';
		try {
			const out = await goBack(sent, asked.value);
			await started(move, out.notice);
		} catch (e) {
			if (e instanceof ApiError && e.status === 409) {
				await read();
				if (plan) {
					changed = `Nothing was changed: ${e.message}. The plan below was read again; read it and say yes again.`;
					status = '';
					await tick();
					changedNote?.focus();
				}
				return;
			}
			await fail(e, 'Not started: ');
		} finally {
			busy = false;
		}
	}
</script>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<FormDialog bind:this={dialog} />
<StepUpDialog bind:this={stepUp} />

<Card id="back" title="Go back" testid="go-back">
	<p>{plan?.ready ? `The app can be given back to ${serverWord(plan.to ?? '')}.` : 'Going back would give the app to the server it came from.'} What was changed on the new server since the move stays there.</p>
	<p><button type="button" onclick={ask} aria-disabled={reading || busy ? 'true' : undefined}>Show what going back would do</button></p>
	{#if changed}<p class="banner" tabindex="-1" bind:this={changedNote} data-testid="back-changed">{changed}</p>{/if}
	{#if plan}
		{#if plan.blocks.length}
			<h3>Blocks going back</h3>
			<ul data-testid="back-blocks">{#each plan.blocks as b, i (i)}<li>{b}</li>{/each}</ul>
		{/if}
		{#if plan.notes.length}
			<h3>Before you go back</h3>
			<ul data-testid="back-notes">{#each plan.notes as n, i (i)}<li>{n}</li>{/each}</ul>
		{/if}
		{#if plan.domains?.length}<MoveDomains domains={plan.domains} from={serverWord(plan.from ?? '')} to={serverWord(plan.to ?? '')} away={plan.ticks.some((t) => t.key === 'server_away')} />{/if}
		{#if plan.ready && (plan.ticks.length || plan.covered_names?.length)}
			<fieldset aria-describedby={tickError ? 'back-tick-error' : undefined}>
				<legend>Say yes to these</legend>
				{#each plan.ticks as t (t.key)}
					<label class="chk"><input type="checkbox" data-back-tick bind:checked={accepted[t.key]} /> <span>{t.text}</span></label>
				{/each}
				{#if plan.covered_names?.length}
					<label class="chk"><input type="checkbox" data-back-tick bind:checked={accepted[COVERED]} /> <span>{coveredText(plan.covered_names, 'way back')}</span></label>
				{/if}
			</fieldset>
		{/if}
		{#if tickError}<p class="error" id="back-tick-error" role="alert">{tickError}</p>{/if}
		{#if plan.ready}
			<p><button type="button" class="danger-confirm" onclick={go} aria-disabled={busy ? 'true' : undefined}>Go back…</button></p>
		{:else}
			<p class="hint">Remove what blocks it, then show it again.</p>
		{/if}
	{/if}
</Card>

<style>
	h3 {
		margin: 0.75rem 0 0.25rem;
		font-size: 0.9375rem;
	}
	ul {
		margin: 0;
		padding-left: 1.25rem;
	}
	fieldset {
		margin: 0.75rem 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	legend {
		font-weight: 700;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	li,
	p,
	span {
		overflow-wrap: anywhere;
	}
</style>
