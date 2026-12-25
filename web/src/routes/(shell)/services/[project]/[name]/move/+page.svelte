<script lang="ts">
	// Move an app to another server (plan 0046 A): choose where, read the plan, answer its ticks,
	// confirm. The plan changes nothing; a change of the form throws it away.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../lib/Alerts.svelte';
	import { ApiError, Cancelled, setStepUpHandler } from '../../../../../../lib/api';
	import Card from '../../../../../../lib/Card.svelte';
	import { bytes } from '../../../../../../lib/docker';
	import Field from '../../../../../../lib/Field.svelte';
	import FormDialog from '../../../../../../lib/FormDialog.svelte';
	import { isOpen, listMoves, movePath, planMove, serverWord, startMove, type MoveInput, type MovePlan } from '../../../../../../lib/moves';
	import MoveDomains from '../../../../../../lib/MoveDomains.svelte';
	import PageHeading from '../../../../../../lib/PageHeading.svelte';
	import { listServers } from '../../../../../../lib/servers';
	import { getService, loadErrorMessage, mutationMessage, servicePath } from '../../../../../../lib/services';
	import StepUpDialog from '../../../../../../lib/StepUpDialog.svelte';

	const project = $derived(page.params.project!);
	const name = $derived(page.params.name!);
	const ref = $derived(`${project}/${name}`);

	/** Where it can go: every server but the one it is on; "local" is this one. */
	let targets: string[] | undefined = $state();
	let loadError = $state('');
	let open: number | undefined = $state();
	let server = $state('');
	let newProject = $state('');
	let minutes = $state('30');
	let keep = $state(false);
	let plan: MovePlan | undefined = $state();
	let accepted: Record<string, boolean> = $state({});
	let busy = $state(false);
	let status = $state('');
	let alert: string | null = $state(null);
	let minutesError: string | undefined = $state();
	let serverError: string | undefined = $state();
	let tickError = $state('');
	let alerts: Alerts | undefined = $state();
	let dialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	const ctrl = new AbortController();

	onMount(async () => {
		setStepUpHandler(() => stepUp!.ask(`to move ${ref}`, 'Move'));
		try {
			const [app, servers] = await Promise.all([getService(ref), listServers(ctrl.signal)]);
			const here = app.server || 'local';
			targets = servers.servers.map((s) => (s.kind === 'local' ? 'local' : s.name)).filter((s) => s !== here);
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
			return;
		}
		// A move of this app that is not over is followed, not started again. A list that cannot
		// be read offers no link; the plan then says that the app is being moved.
		listMoves(ctrl.signal).then((out) => (open = out.moves.find((m) => isOpen(m.state) && (m.from === ref || m.to === ref))?.id), () => {});
	});
	onDestroy(() => {
		ctrl.abort();
		setStepUpHandler(undefined);
		dialog?.close();
	});

	const input = (): MoveInput => ({
		service: ref,
		server,
		...(newProject.trim() ? { project: newProject.trim() } : {}),
		...(Number(minutes) !== 30 ? { max_down_min: Number(minutes) } : {}),
		...(keep ? { keep_name: true } : {})
	});
	/** The form changed: the plan was of something else. */
	function stale() {
		plan = undefined;
		accepted = {};
		keep = false;
		tickError = '';
		status = '';
	}

	async function fail(e: unknown, prefix: string) {
		status = '';
		if (e instanceof Cancelled) {
			status = 'Cancelled. Nothing was moved.';
			return;
		}
		if (!(e instanceof ApiError)) throw e;
		const msg = await mutationMessage(e);
		if (msg === undefined) return;
		alert = e.code === 'network' ? 'The connection was lost. The move may or may not have started: open the app again to see.' : `${prefix}${msg}`;
		await tick();
		alerts?.focus();
	}

	async function check(e?: SubmitEvent) {
		e?.preventDefault();
		if (busy) return;
		serverError = server ? undefined : 'Choose a server.';
		const n = Number(minutes);
		minutesError = Number.isInteger(n) && n >= 1 && n <= 360 ? undefined : 'A whole number from 1 to 360.';
		if (serverError || minutesError) return;
		busy = true;
		alert = null;
		status = 'Working out what a move would do…';
		try {
			plan = await planMove(input(), ctrl.signal);
			accepted = {};
			tickError = '';
			status = plan.ready ? 'The plan is below. Nothing was changed.' : `The plan is below: something blocks the move. Nothing was changed.`;
		} catch (err) {
			plan = undefined;
			await fail(err, 'No plan: ');
		} finally {
			busy = false;
		}
	}

	/** The tick for the names a DNS check on the target covers; no server key has this form. */
	const COVERED = 'covered names';

	async function move() {
		if (busy || !plan) return;
		const ticks = plan.ticks;
		const covered = plan.covered_names ?? [];
		if (ticks.some((t) => !accepted[t.key]) || (covered.length && !accepted[COVERED])) {
			tickError = '';
			await tick();
			tickError = 'Tick each point under "Say yes to these" first.';
			document.querySelector<HTMLInputElement>('[data-tick]:not(:checked)')?.focus();
			return;
		}
		tickError = '';
		const sent = { ...input(), accept: ticks.map((t) => t.key), ...(covered.length ? { accept_names: covered } : {}) };
		const asked = await dialog?.ask({
			title: `Move ${sent.service} to ${serverWord(plan.to)}?`,
			lines: [plan.outage, `The new app is ${plan.project}/${name}. ${serverWord(plan.from)} keeps its stopped copy and its data.`, 'This needs a fresh two-factor code.'],
			label: `Type ${sent.service} to confirm`,
			value: '',
			match: sent.service,
			invalid: `Type ${sent.service} exactly.`,
			confirm: 'Move',
			danger: true
		});
		if (!asked?.ok) {
			status = 'Cancelled. Nothing was moved.';
			return;
		}
		busy = true;
		alert = null;
		status = 'Asking for the move…';
		try {
			const out = await startMove(sent, asked.value);
			await goto(movePath(out.move));
		} catch (err) {
			await fail(err, 'Not moved: ');
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>Move {ref} · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Move {ref}</PageHeading>
		<p class="sub"><a href={servicePath({ project, name })}>Back to the app</a></p>
	</div>
</div>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<FormDialog bind:this={dialog} />
<StepUpDialog bind:this={stepUp} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: {loadError}</p>
{:else if targets === undefined}
	<p class="note">Loading…</p>
{:else if open !== undefined}
	<p class="banner" data-testid="move-open">A move of this app is not over. <a href={movePath(open)}>Follow it</a></p>
{:else if targets.length === 0}
	<p class="note">There is no other server to move to. <a href="/servers">Add one on the Servers page</a>.</p>
{:else}
	<div class="stack">
		<Card id="where" title="Where to">
			<form novalidate onsubmit={check}>
				<div class="field">
					<label for="move-server">Server</label>
					<select id="move-server" bind:value={server} onchange={stale} aria-describedby={serverError ? 'move-server-error' : undefined} aria-invalid={serverError ? 'true' : undefined}>
						<option value="" disabled>Choose a server</option>
						{#each targets as t (t)}<option value={t}>{t === 'local' ? 'This server' : t}</option>{/each}
					</select>
					{#if serverError}<p class="error" id="move-server-error">{serverError}</p>{/if}
				</div>
				<div oninput={stale}>
					<Field id="move-project" label="New project name (optional)" bind:value={newProject} autocomplete="off" hint="The app gets a new project. Empty: ServerDock chooses a name." />
					<Field id="move-minutes" label="Give up after (minutes of outage)" bind:value={minutes} inputmode="numeric" hint="1 to 360. After that the app is started where it was." error={minutesError} />
				</div>
				<p><button type="submit" class={plan ? '' : 'primary'} aria-disabled={busy ? 'true' : undefined}>Show the plan</button></p>
			</form>
		</Card>

		{#if plan}
			<Card id="plan" title="Plan: {serverWord(plan.from)} to {serverWord(plan.to)}" testid="move-plan">
				{#if plan.blocks.length}
					<h3>Blocks the move</h3>
					<ul data-testid="move-blocks">{#each plan.blocks as b, i (i)}<li>{b}</li>{/each}</ul>
				{/if}
				<h3>What goes along</h3>
				<p>The new app is <code>{plan.project}/{name}</code>.</p>
				{#if plan.image}<p>{plan.image}</p>{/if}
				{#if plan.volumes.length}
					<p>The contents of these volumes are copied:</p>
					<ul>
						{#each plan.volumes as v (v)}<li><code>{v}</code>: {plan.volume_bytes?.[v] == null ? '◌ size not read' : bytes(plan.volume_bytes[v]!)}</li>{/each}
					</ul>
					<p>Free on {serverWord(plan.to)}: {plan.free_bytes == null ? '◌ not read' : bytes(plan.free_bytes)}.</p>
				{:else}
					<p>No volume is copied: the app has none.</p>
				{/if}
				{#if plan.domains}<MoveDomains domains={plan.domains} from={serverWord(plan.from)} to={serverWord(plan.to)} />{/if}
				<h3>Stays behind</h3>
				<ul>{#each plan.stays as s, i (i)}<li>{s}</li>{/each}</ul>
				<h3>Outage</h3>
				<p>{plan.outage}</p>
				{#if plan.can_keep_name}
					<label class="chk"><input type="checkbox" bind:checked={keep} onchange={() => void check()} /> Keep the name <code>{project}</code> for the new project</label>
				{/if}
				{#if plan.ready && (plan.ticks.length || plan.covered_names?.length)}
					<fieldset aria-describedby={tickError ? 'tick-error' : undefined}>
						<legend>Say yes to these</legend>
						{#each plan.ticks as t (t.key)}
							<label class="chk"><input type="checkbox" data-tick bind:checked={accepted[t.key]} /> <span>{t.text}</span></label>
						{/each}
						{#if plan.covered_names?.length}
							<label class="chk"><input type="checkbox" data-tick bind:checked={accepted[COVERED]} /> <span>The DNS check lets {serverWord(plan.to)} get certificates for these names of apps on other servers, and it keeps them even if the move fails: {plan.covered_names.join(', ')}.</span></label>
						{/if}
					</fieldset>
				{/if}
				{#if tickError}<p class="error" id="tick-error" role="alert">{tickError}</p>{/if}
				{#if plan.ready}
					<p><button type="button" class="danger-confirm" onclick={move} aria-disabled={busy ? 'true' : undefined}>Move the app…</button></p>
				{:else}
					<p class="hint">Remove what blocks it, then show the plan again.</p>
				{/if}
			</Card>
		{/if}
	</div>
{/if}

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
	code,
	p,
	span {
		overflow-wrap: anywhere;
	}
</style>
