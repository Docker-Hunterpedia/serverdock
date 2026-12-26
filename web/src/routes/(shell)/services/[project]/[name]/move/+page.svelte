<script lang="ts">
	// Move an app to another server (plan 0046 A): choose where, read the plan, answer its ticks,
	// confirm. The plan changes nothing; a change of the form throws it away.
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../../../../lib/Alerts.svelte';
	import { ApiError, Cancelled, setStepUpHandler } from '../../../../../../lib/api';
	import ConfirmDialog from '../../../../../../lib/ConfirmDialog.svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import { bytes } from '../../../../../../lib/docker';
	import Field from '../../../../../../lib/Field.svelte';
	import FormDialog from '../../../../../../lib/FormDialog.svelte';
	import { COVERED, coveredText, isOpen, listMoves, movePath, planMove, serverWord, startCopy, startMove, type ListedMove, type MoveInput, type MovePlan, type Secrets } from '../../../../../../lib/moves';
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
	let open: ListedMove | undefined = $state();
	let mode = $state<'move' | 'copy'>('move');
	let secrets: Secrets = $state('copy');
	/** False once a plan said that this ServerDock cannot copy. */
	let canCopy = $state(true);
	const copying = $derived(mode === 'copy');
	/** What was last asked for: the radio buttons can be changed while the request runs. */
	let sending: 'move' | 'copy' = 'move';
	let ask: ConfirmDialog | undefined = $state();
	let server = $state('');
	let newProject = $state('');
	let minutes = $state('30');
	let keep = $state(false);
	let plan: MovePlan | undefined = $state();
	/** What the plan on screen was read for, and what is sent: never the form as it is now. */
	let planned: MoveInput | undefined = $state();
	/** Counts the reads: an answer to an older one is dropped. */
	let read = 0;
	let reading = $state(false);
	let changed = $state('');
	let changedNote: HTMLElement | undefined = $state();
	let gone = false;
	beforeNavigate(() => (dialog?.close(), ask?.close()));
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
		setStepUpHandler(() => stepUp!.ask(`to ${sending} ${ref}`, sending === 'copy' ? 'Copy' : 'Move'));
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
		listMoves(ctrl.signal).then((out) => (open = out.moves.find((m) => isOpen(m.state) && (m.from === ref || m.to === ref))), () => {});
	});
	onDestroy(() => {
		gone = true;
		ctrl.abort();
		setStepUpHandler(undefined);
		dialog?.close();
	});

	const input = (): MoveInput => ({
		service: ref,
		server,
		...(newProject.trim() ? { project: newProject.trim() } : {}),
		// A copy stops nothing and takes no name; the server refuses both settings for one.
		...(copying ? { mode: 'copy' as const, secrets } : { ...(Number(minutes) !== 30 ? { max_down_min: Number(minutes) } : {}), ...(keep ? { keep_name: true } : {}) })
	});
	/** The form changed: the plan was of something else, and so is one still being read. */
	function stale() {
		read++;
		reading = false;
		plan = undefined;
		planned = undefined;
		accepted = {};
		keep = false;
		tickError = '';
		status = '';
		changed = '';
	}

	async function fail(e: unknown, prefix: string, what: 'move' | 'copy' = mode) {
		status = '';
		if (e instanceof Cancelled) {
			status = `Cancelled. Nothing was ${what === 'copy' ? 'copied' : 'moved'}.`;
			return;
		}
		if (!(e instanceof ApiError)) throw e;
		const msg = await mutationMessage(e);
		if (msg === undefined) return;
		alert = e.code === 'network' ? `The connection was lost. The ${what} may or may not have started: open the app again to see.` : `${prefix}${msg}`;
		await tick();
		alerts?.focus();
	}

	function check(e: SubmitEvent) {
		e.preventDefault();
		if (busy || reading) return;
		changed = '';
		void readPlan();
	}

	/** Reads the plan for the form as it is. Until it is here the plan on screen cannot be used. */
	async function readPlan() {
		serverError = server ? undefined : 'Choose a server.';
		const n = Number(minutes);
		minutesError = copying || (Number.isInteger(n) && n >= 1 && n <= 360) ? undefined : 'A whole number from 1 to 360.';
		if (serverError || minutesError) return;
		const mine = ++read;
		const asked = input();
		planned = undefined;
		accepted = {};
		tickError = '';
		reading = true;
		alert = null;
		status = `Working out what a ${mode} would do…`;
		try {
			const out = await planMove(asked, ctrl.signal);
			if (mine !== read) return;
			if (out.can_copy === false) {
				canCopy = false;
				if (asked.mode === 'copy') {
					mode = 'move';
					status = '';
					alert = 'This ServerDock cannot copy apps, only move them.';
					await tick();
					alerts?.focus();
					return;
				}
			}
			plan = out;
			planned = asked;
			status = changed ? '' : out.ready ? 'The plan is below. Nothing was changed.' : `The plan is below: something blocks the ${asked.mode ?? 'move'}. Nothing was changed.`;
		} catch (err) {
			if (mine !== read) return;
			plan = undefined;
			await fail(err, 'No plan: ');
		} finally {
			if (mine === read) reading = false;
		}
	}

	const capital = (w: string) => w.charAt(0).toUpperCase() + w.slice(1);
	/** With the name kept the two projects swap: the new app has the old name, and the old one the new. */
	const namesAfter = (kept: boolean, p: MovePlan) =>
		kept ? `The new app takes the name ${ref}; the old one is then called ${p.project}/${name}.` : `The new app is ${p.project}/${name}.`;

	async function move() {
		if (busy || !plan || !planned) return;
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
		const what = planned.mode === 'copy' ? 'copy' : 'move';
		const accept = ticks.map((t) => t.key);
		const to = serverWord(plan.to);
		let start: () => ReturnType<typeof startMove>;
		if (what === 'copy') {
			const { mode: _, ...input } = planned;
			const sent = { ...input, plan: plan.plan, accept };
			const ok = await ask?.ask({
				title: `Copy ${sent.service} to ${to}?`,
				lines: [
					plan.outage,
					`A new app ${plan.project}/${name} is made on ${to}.`,
					sent.secrets === 'names' ? `Secret variables and files are left out.${plan.volumes.length ? ' What the volumes hold goes along, secrets included.' : ''}` : `Secret variables and files are copied to ${to}.`,
					'This needs a fresh two-factor code.'
				],
				confirm: 'Copy'
			});
			if (!ok) {
				status = 'Cancelled. Nothing was copied.';
				return;
			}
			start = () => startCopy(sent);
		} else {
			const sent = { ...planned, plan: plan.plan, accept, ...(covered.length ? { accept_names: covered } : {}) };
			const asked = await dialog?.ask({
				title: `Move ${sent.service} to ${to}?`,
				lines: [plan.outage, `${namesAfter(!!sent.keep_name, plan)} ${capital(serverWord(plan.from))} keeps its data, variables and files.`, 'This needs a fresh two-factor code.'],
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
			start = () => startMove(sent, asked.value);
		}
		sending = what;
		busy = true;
		alert = null;
		status = `Asking for the ${what}…`;
		try {
			const out = await start();
			// Somebody who left the page is not taken back to it.
			if (!gone) await goto(movePath(out.move));
		} catch (err) {
			// The server judged something else than what was read and agreed to.
			// A new block is refused before the plan is compared, so every conflict reads again.
			if (err instanceof ApiError && (err.status === 409 || err.code === 'plan_changed' || err.code === 'names_covered')) {
				status = '';
				await readPlan();
				// Said only when there is a plan below; otherwise the alert says why there is none.
				if (plan) {
					changed = `Nothing was ${what === 'copy' ? 'copied' : 'moved'}: ${err.message}. The plan below was read again; read it and say yes again.`;
					status = '';
					await tick();
					changedNote?.focus();
					return;
				}
				if (alert) return;
			}
			await fail(err, what === 'copy' ? 'Not copied: ' : 'Not moved: ', what);
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>{copying ? 'Copy' : 'Move'} {ref} · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>{copying ? 'Copy' : 'Move'} {ref}</PageHeading>
		<p class="sub"><a href={servicePath({ project, name })}>Back to the app</a></p>
	</div>
</div>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<FormDialog bind:this={dialog} />
<ConfirmDialog bind:this={ask} />
<StepUpDialog bind:this={stepUp} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: {loadError}</p>
{:else if targets === undefined}
	<p class="note">Loading…</p>
{:else if open !== undefined}
	<p class="banner" data-testid="move-open">A {open.mode === 'copy' ? 'copy' : 'move'} of this app is not over. <a href={movePath(open.id)}>Follow it</a></p>
{:else if targets.length === 0}
	<p class="note">There is no other server to move or copy to. <a href="/servers">Add one on the Servers page</a>.</p>
{:else}
	<div class="stack">
		<Card id="where" title="Where to">
			<form novalidate onsubmit={check}>
				{#if canCopy}
					<fieldset onchange={stale}>
						<legend>What to do</legend>
						<label class="chk"><input type="radio" name="mode" value="move" bind:group={mode} /> <span>Move the app there</span></label>
						<label class="chk"><input type="radio" name="mode" value="copy" bind:group={mode} /> <span>Copy it there; this one keeps running</span></label>
					</fieldset>
				{/if}
				{#if copying}
					<fieldset onchange={stale}>
						<legend>Secret variables and files</legend>
						<label class="chk"><input type="radio" name="secrets" value="copy" bind:group={secrets} /> <span>Copy them too</span></label>
						<label class="chk"><input type="radio" name="secrets" value="names" bind:group={secrets} /> <span>Leave them out, and list their names</span></label>
					</fieldset>
				{/if}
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
					{#if !copying}<Field id="move-minutes" label="Give up after (minutes of outage)" bind:value={minutes} inputmode="numeric" hint="1 to 360. After that the app is started where it was." error={minutesError} />{/if}
				</div>
				<p><button type="submit" class={plan ? '' : 'primary'} aria-disabled={busy ? 'true' : undefined}>Show the plan</button></p>
			</form>
		</Card>

		{#if changed}<p class="banner" tabindex="-1" bind:this={changedNote} data-testid="plan-changed">{changed}</p>{/if}
		{#if plan}
			<Card id="plan" title="Plan: {serverWord(plan.from)} to {serverWord(plan.to)}" testid="move-plan">
				{#if plan.blocks.length}
					<h3>Blocks the {planned?.mode ?? mode}</h3>
					<ul data-testid="move-blocks">{#each plan.blocks as b, i (i)}<li>{b}</li>{/each}</ul>
				{/if}
				<h3>What goes along</h3>
				<p>{namesAfter(!!planned?.keep_name, plan)}</p>
				{#if plan.variables !== undefined}<p data-testid="move-counts">Variables: {plan.variables}, of them secret: {plan.secrets}. Config files: {plan.files}.</p>{/if}
				{#if plan.goes?.length}
					<p>{planned?.mode === 'copy' ? `Secrets that go to ${serverWord(plan.to)}, and what else holds some:` : 'Also handed over to the new app:'}</p>
					<ul data-testid="move-goes">{#each plan.goes as g, i (i)}<li>{g}</li>{/each}</ul>
				{/if}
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
				<!-- A copy gets no domain: the original keeps its names. -->
				{#if plan.domains && planned?.mode !== 'copy'}<MoveDomains domains={plan.domains} from={serverWord(plan.from)} to={serverWord(plan.to)} />{/if}
				<h3>Stays behind</h3>
				<ul>{#each plan.stays as s, i (i)}<li>{s}</li>{/each}</ul>
				<h3>Outage</h3>
				<p>{plan.outage}</p>
				{#if (plan.can_keep_name || keep) && !copying}
					<label class="chk"><input type="checkbox" bind:checked={keep} onchange={() => void readPlan()} /> <span>Keep the name <code>{project}</code> for the new project</span></label>
				{/if}
				{#if planned && plan.ready && (plan.ticks.length || plan.covered_names?.length)}
					<fieldset aria-describedby={tickError ? 'tick-error' : undefined}>
						<legend>Say yes to these</legend>
						{#each plan.ticks as t (t.key)}
							<label class="chk"><input type="checkbox" data-tick bind:checked={accepted[t.key]} /> <span>{t.text}</span></label>
						{/each}
						{#if plan.covered_names?.length}
							<label class="chk"><input type="checkbox" data-tick bind:checked={accepted[COVERED]} /> <span>{coveredText(plan.covered_names, 'move')}</span></label>
						{/if}
					</fieldset>
				{/if}
				{#if tickError}<p class="error" id="tick-error" role="alert">{tickError}</p>{/if}
				{#if !planned}
					<p class="hint">Reading the plan again…</p>
				{:else if plan.ready}
					<p><button type="button" class="danger-confirm" onclick={move} aria-disabled={busy ? 'true' : undefined}>{copying ? 'Copy' : 'Move'} the app…</button></p>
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
