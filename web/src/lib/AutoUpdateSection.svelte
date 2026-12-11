<script lang="ts">
	// Service > Settings > Auto-update (plan 0021 D15). Turning on, changing and resuming ask for a fresh two-factor code;
	// turning off does not (it only removes unattended change). The window's zone is the browser's.
	import { tick } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from './api';
	import Alerts from './Alerts.svelte';
	import { hhmm, lastText, levelWord, toMinutes, windowText, type AutoUpdate } from './autoupdate';
	import { mutationMessage } from './services';
	import type { ServiceCtx } from './servicectx.svelte';

	let { ctx, reason }: { ctx: ServiceCtx; reason: (why: string) => void } = $props();
	const a = $derived((ctx.service?.auto_update ?? { available: false, enabled: false, paused: false }) as AutoUpdate);
	const last = $derived(a.last ? lastText(a.last) : '');
	const levels = $derived(a.levels?.length ? a.levels : ['patch']);
	const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;

	let editing = $state(false);
	let level = $state('patch');
	let from = $state('');
	let to = $state('');
	let loud = $state(false);
	let skip = $state(true);
	let error: string | null = $state(null);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();

	function open() {
		level = levels.includes(a.level ?? '') ? a.level! : levels[0];
		[from, to] = a.window ? [hhmm(a.window.start), hhmm(a.window.end)] : ['', ''];
		loud = a.notify === 'loud';
		error = null;
		editing = true;
		void tick().then(() => document.getElementById('au-level')?.focus());
	}
	const fail = async (m: string) => {
		error = m;
		await tick();
		alerts?.focus();
	};
	async function run(name: string, input: object, ok: string, step = '') {
		if (busy || !ctx.idle()) return;
		busy = true;
		status = '';
		try {
			reason(step);
			const call = () => runAction<{ auto_update: AutoUpdate }>(name, input);
			const out = await (step ? withStepUp(call) : call());
			ctx.service = { ...ctx.service!, auto_update: out.auto_update } as typeof ctx.service;
			[status, error, editing] = [ok, null, false];
		} catch (e) {
			if (e instanceof ApiError && e.status === 401) return void (await ctx.fail(e));
			if (!(e instanceof Cancelled || e instanceof ApiError)) throw e;
			await fail(`Not changed: ${e instanceof ApiError ? mutationMessage(e) : 'no fresh code was given.'}`);
		} finally {
			busy = false;
			reason('');
		}
	}
	async function save(e: SubmitEvent) {
		e.preventDefault();
		const [s, t] = [toMinutes(from), toMinutes(to)];
		if (from + to !== '' && (s !== s || t !== t || s === t)) {
			return fail('Not changed: enter two different times, or leave both empty.');
		}
		await run('services.auto_update_set', { service: ctx.ref, level, notify: loud ? 'loud' : 'quiet', ...(from ? { window: { start: s, end: t, tz: a.window?.tz ?? zone } } : {}) }, 'Saved. Auto-update is on.', `to turn on auto-update for ${ctx.ref}`);
	}
</script>

<section aria-labelledby="h-autoupdate" data-testid="auto-update">
	<h2 id="h-autoupdate" tabindex="-1">Auto-update</h2>
	<Alerts {error} links={[]} {status} bind:this={alerts} />
	<p class="note"><b>Auto-update: {a.enabled ? (a.paused ? 'paused' : 'on') : a.available ? 'off' : 'not available'}.</b>
		{#if !a.available}{a.why_not}{:else if !a.enabled}{a.off_reason ?? 'You deploy newer images yourself.'}{:else}{levelWord(a.level)}, {windowText(a.window)}.{/if}
		{#if last}{' '}Last: {last}.{/if}
		{#if a.enabled}{' '}{a.candidate ? `Waiting: ${a.candidate.ref}.` : ''} {a.waiting ?? ''}{/if}</p>
	{#if a.enabled && a.paused}
		<p class="warn"><span aria-hidden="true">✕</span> <b>Paused.</b> {a.paused_reason}</p>
		<label class="chk"><input type="checkbox" bind:checked={skip} /> Don't try {a.last?.to ?? 'that version'} again</label>
	{/if}

	{#if a.available && !editing}
		<div class="actions">
			{#if a.enabled && a.paused}<button type="button" class="primary" aria-disabled={busy ? 'true' : undefined} onclick={() => run('services.auto_update_resume', { service: ctx.ref, skip_failed: skip }, 'Auto-update resumed.', `to resume auto-update for ${ctx.ref}`)}>Resume…</button>{/if}
			<button type="button" class={a.enabled ? '' : 'primary'} onclick={open}>{a.enabled ? 'Change…' : 'Turn on auto-update…'}</button>
			{#if a.enabled}<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => run('services.auto_update_off', { service: ctx.ref }, 'Auto-update is off.')}>Turn off</button>{/if}
		</div>
	{/if}

	{#if editing}
		<form novalidate onsubmit={save}>
			<fieldset>
				<legend>What to update</legend>
				<div class="choices">
					{#each levels as l, i (l)}
						<label class="choice"><input type="radio" id={i ? undefined : 'au-level'} name="au-level" value={l} bind:group={level} aria-describedby="au-lh" /> {levelWord(l)} updates</label>
					{/each}
				</div>
				<p id="au-lh" class="hint">{a.level_hint} Never a new major version.</p>
			</fieldset>
			<fieldset>
				<legend>When</legend>
				<div class="formgrid">
					<div class="field"><label for="au-from">From</label><input id="au-from" type="time" bind:value={from} aria-describedby="au-wh" /></div>
					<div class="field"><label for="au-to">To</label><input id="au-to" type="time" bind:value={to} aria-describedby="au-wh" /></div>
				</div>
				<p id="au-wh" class="hint">Times are {a.window?.tz ?? zone}. Leave both empty for any time.</p>
			</fieldset>
			<label class="chk"><input type="checkbox" bind:checked={loud} /> Tell me when an update succeeds</label>
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save auto-update</button>
				<button type="button" onclick={() => (editing = false)}>Cancel</button>
			</div>
			<p class="hint">Saving asks for a fresh two-factor code.</p>
		</form>
	{/if}
</section>
