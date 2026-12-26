<script lang="ts">
	// Service > Settings > Auto-update (plan 0021 D15). Turning on, changing and resuming ask for a fresh two-factor code;
	// turning off does not (it only removes unattended change). The window's zone is the browser's.
	import { tick } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp, actionCall, type ActionInput, type ActionName } from './api';
	import Alerts from './Alerts.svelte';
	import { hhmm, lastText, levelWord, toMinutes, windowText, type AutoUpdate } from './autoupdate';
	import { notDone } from './services';
	import type { ServiceCtx } from './servicectx.svelte';

	let { ctx, reason }: { ctx: ServiceCtx; reason: (why: string) => void } = $props();
	const a = $derived((ctx.service?.auto_update ?? { available: false, enabled: false, paused: false }) as AutoUpdate);
	const last = $derived(a.last ? lastText(a.last) : null);
	const failedUpdate = $derived(a.last?.outcome === 'failed' || a.last?.outcome === 'rolled_back');
	const levels = $derived(a.levels?.length ? a.levels : ['patch']);
	const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;

	let editing = $state(false);
	let level = $state('patch');
	let timed = $state(false);
	let from = $state('');
	let to = $state('');
	let loud = $state(false);
	let skip = $state(true);
	let error: string | null = $state(null);
	let winErr = $state('');
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();

	function open() {
		level = levels.includes(a.level ?? '') ? a.level! : levels[0];
		timed = !!a.window;
		[from, to] = a.window ? [hhmm(a.window.start), hhmm(a.window.end)] : ['', ''];
		loud = a.notify === 'loud';
		[error, winErr] = [null, ''];
		editing = true;
		void tick().then(() => document.getElementById('au-level')?.focus());
	}
	async function close() {
		editing = false;
		await tick();
		document.getElementById('au-open')?.focus();
	}
	const fail = async (m: string) => {
		error = m;
		await tick();
		alerts?.focus();
	};
	async function run<N extends ActionName>(name: N, input: ActionInput<N>, ok: string, step = '') {
		if (busy || !ctx.idle()) return;
		busy = true;
		status = error = '';
		await tick();
		try {
			reason(step);
			const call = () => runAction<{ auto_update: AutoUpdate }>(...actionCall(name, input));
			const out = await (step ? withStepUp(call) : call());
			ctx.service = { ...ctx.service!, auto_update: out.auto_update } as typeof ctx.service;
			[status, error, editing, skip] = [ok, null, false, true];
			await tick();
			alerts?.focusStatus();
		} catch (e) {
			if (e instanceof ApiError && e.status === 401) return void (await ctx.fail(e));
			if (!(e instanceof Cancelled || e instanceof ApiError)) throw e;
			await fail(e instanceof ApiError ? notDone('Not changed: ', e) : 'Not changed: no fresh code was given.');
		} finally {
			busy = false;
			reason('');
		}
	}
	async function save(e: SubmitEvent) {
		e.preventDefault();
		const [s, t] = [toMinutes(from), toMinutes(to)];
		if (timed && (s !== s || t !== t || s === t)) {
			winErr = 'Enter two different times in 24-hour form, for example 03:00 and 05:00.';
			return fail(winErr);
		}
		await run('services.auto_update_set', { service: ctx.ref, level, notify: loud ? 'loud' : 'quiet', ...(timed ? { window: { start: s, end: t, tz: a.window?.tz ?? zone } } : {}) }, 'Saved. Auto-update is on.', `to turn on auto-update for ${ctx.ref}`);
	}
</script>

<section aria-labelledby="h-autoupdate" data-testid="auto-update">
	<h2 id="h-autoupdate" tabindex="-1">Auto-update</h2>
	<Alerts {error} links={winErr ? [{ id: 'au-from', text: 'From and To' }] : []} {status} bind:this={alerts} />
	<p class="note"><b>Auto-update: {a.enabled ? (a.paused ? 'paused' : 'on') : a.available ? 'off' : 'not available'}.</b>
		{#if !a.available}{a.why_not}{:else if !a.enabled}{a.off_reason ?? 'You deploy newer images yourself.'}{:else}{levelWord(a.level)} updates, {windowText(a.window)}.{/if}
		{#if last}{' '}Last: <span aria-hidden="true">{last.glyph}</span> {last.text}.{/if}
		{#if a.enabled && a.candidate}{' '}Waiting: {a.candidate.ref}.{/if}
		{#if a.enabled && a.waiting}{' '}{a.waiting}{/if}</p>
	{#if a.enabled && a.paused}
		<p class="warn"><span aria-hidden="true">◌</span> {a.paused_reason}</p>
	{/if}

	{#if a.available && !editing}
		<div class="actions">
			{#if a.enabled && a.paused}
				<div role="group" aria-label="Resume auto-update for {ctx.ref}" class="resume">
					{#if failedUpdate}
						<label class="chk"><input type="checkbox" bind:checked={skip} aria-describedby="au-sh" /> Don't try {a.last?.to ?? 'that version'} again</label>
						<p id="au-sh" class="hint">Only newer versions are tried. Clear this to try it once more.</p>
					{:else}
						<p class="hint">Auto-update was paused before any update started. Resuming lets the next check go ahead.</p>
					{/if}
					<button type="button" class="primary" aria-disabled={busy ? 'true' : undefined} onclick={() => run('services.auto_update_resume', { service: ctx.ref, ...(failedUpdate ? { skip_failed: skip } : {}) }, 'Auto-update resumed.', `to resume auto-update for ${ctx.ref}`)}>Resume…</button>
				</div>
			{/if}
			<button type="button" id="au-open" class={a.enabled ? '' : 'primary'} onclick={open}>{a.enabled ? 'Change…' : 'Turn on auto-update…'}</button>
			{#if a.enabled}<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => run('services.auto_update_off', { service: ctx.ref }, 'Auto-update is off.')}>Turn off auto-update</button>{/if}
		</div>
	{/if}

	{#if editing}
		<form novalidate onsubmit={save}>
			<fieldset>
				<legend>What to update</legend>
				<div class="choices">
					{#each levels as l, i (l)}
						<label class="choice"><input type="radio" id={i ? undefined : 'au-level'} name="au-level" value={l} bind:group={level} aria-describedby="au-lh" /> {l === 'minor' ? 'Minor and patch' : levelWord(l)} updates</label>
					{/each}
				</div>
				<p id="au-lh" class="hint">{a.level_hint} Never a new major version.</p>
			</fieldset>
			<fieldset>
				<legend>When</legend>
				<div class="choices">
					<label class="choice"><input type="radio" name="au-when" checked={!timed} onchange={() => ((timed = false), (winErr = ''))} /> Any time</label>
					<label class="choice"><input type="radio" name="au-when" checked={timed} onchange={() => (timed = true)} /> Only between</label>
				</div>
				<div class="formgrid">
					<div class="field"><label for="au-from">From</label><input id="au-from" type="time" bind:value={from} disabled={!timed} aria-invalid={winErr ? 'true' : undefined} aria-describedby="au-wh{winErr ? ' au-window-error' : ''}" oninput={() => (winErr = '')} /></div>
					<div class="field"><label for="au-to">To</label><input id="au-to" type="time" bind:value={to} disabled={!timed} aria-invalid={winErr ? 'true' : undefined} aria-describedby="au-wh{winErr ? ' au-window-error' : ''}" oninput={() => (winErr = '')} /></div>
				</div>
				{#if winErr}<p id="au-window-error" class="error">{winErr}</p>{/if}
				<p id="au-wh" class="hint">24-hour times in {a.window?.tz ?? zone}. A window that ends before it starts runs past midnight (22:00 to 02:00 ends the next day).</p>
			</fieldset>
			<label class="chk"><input type="checkbox" bind:checked={loud} /> Tell me when an update succeeds</label>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save auto-update'}</button>
				<button type="button" onclick={close}>Cancel</button>
			</div>
			<p class="hint">Saving asks for a fresh two-factor code.</p>
		</form>
	{/if}
</section>

<style>
	.warn {
		border: 2px solid var(--text);
		border-radius: 0.5rem;
		padding: 0.5rem 0.75rem;
	}
</style>
