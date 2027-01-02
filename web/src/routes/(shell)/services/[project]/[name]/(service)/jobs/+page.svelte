<script lang="ts">
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Line from '../../../../../../../lib/Line.svelte';
	// Service > Jobs (plan 0037): scheduled jobs, the commands around a deploy, the recent runs with their output,
	// and a command run once (plan 0038).
	// Loaded on navigation and by Refresh; asked again every 3 s only while a job runs and the page is visible.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { ApiError, runAction, actionCall, type ActionInput, type ActionName } from '../../../../../../../lib/api';
	import Card from '../../../../../../../lib/Card.svelte';
	import CommandField from '../../../../../../../lib/CommandField.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../../../../lib/Dialog.svelte';
	import Field from '../../../../../../../lib/Field.svelte';
	import Mark from '../../../../../../../lib/Mark.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import RunOutput from '../../../../../../../lib/RunOutput.svelte';
	import { intField, loadErrorMessage, notDone, type ServiceChange } from '../../../../../../../lib/services';
	import { getConfigFile, mark, overriddenNotice, type ConfigFile } from '../../../../../../../lib/configfile';
	import { isAdmin } from '../../../../../../../lib/me.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { DAYS, argvOf, cronOf, lineOf, runMark, scheduleText, took, whenOf, type CommandLine, type CronJob, type OneOff, type TaskRun } from '../../../../../../../lib/tasks';
	import { absolute } from '../../../../../../../lib/time';

	const ctx = useService();
	let jobs: CronJob[] | undefined = $state();
	let runs: TaskRun[] = $state([]);
	let once: OneOff[] = $state([]);
	let loadError = $state('');
	let confirmDialog: ConfirmDialog | undefined = $state();
	let output: RunOutput | undefined = $state();
	// A member runs and stops the jobs that exist; adding them, the deploy commands and one-off commands (any program with
	// the app's secrets, and their text) are an administrator's.
	const may = isAdmin();
	type Sure = { [N in ActionName]: [name: N, input: ActionInput<N>] }[ActionName];
	const sure = <T,>(...[name, input]: Sure) => runAction<T>(...actionCall(name, input));
	let timer: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;

	/** What ended since the last look, in words: a result that nobody clicked for is announced too. */
	function ended(j: CronJob[], o: OneOff[]): string {
		const done = o.filter((r) => r.state !== 'running' && once.some((x) => x.id === r.id && x.state === 'running')).map((r) => `${lineOf(r.command).text}: ${runMark(r).word}.`);
		for (const x of j) if (!x.running && x.last && jobs?.some((y) => y.name === x.name && y.running)) done.push(`${x.name}: ${runMark(x.last).word}.`);
		return done.join(' ');
	}

	/** Reads the lists; returns what ended meanwhile. */
	async function load(): Promise<string> {
		let news = '';
		clearTimeout(timer);
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const service = ctx.ref;
		// A static site runs nothing: it has no jobs and no one-off commands to read.
		if (ctx.service?.static) return '';
		try {
			const [j, r, o] = await Promise.all([runAction<{ jobs: CronJob[] }>('cron.list', { service }, c.signal), runAction<{ runs: TaskRun[] }>('cron.runs', { service, limit: 20 }, c.signal), may ? runAction<{ runs: OneOff[] }>('services.command_runs', { service }, c.signal) : { runs: [] }]);
			if (c !== ctrl) return '';
			news = ended(j.jobs, o.runs);
			const from = (document.activeElement as HTMLElement | null)?.dataset.stop;
			[jobs, runs, once, loadError] = [j.jobs, r.runs, o.runs, ''];
			await tick();
			// The Stop button of a run that ended is gone: the keyboard stays at its list.
			if (from && document.activeElement === document.body) document.getElementById(`${from}-title`)?.focus();
			if (news && !ctx.busy && !ctx.error) ctx.say(news);
		} catch (e) {
			const m = await loadErrorMessage(e);
			if (c !== ctrl || m === undefined) return '';
			loadError = m;
		}
		if (going() && document.visibilityState !== 'hidden') timer = setTimeout(load, 3000);
		return news;
	}
	const going = () => jobs?.some((j) => j.running) || once.some((o) => o.state === 'running');
	const seen = () => document.visibilityState !== 'hidden' && going() && void load();
	// serverdock.toml: a command it names around a deploy wins over the one saved here.
	let config: ConfigFile | undefined = $state();
	onMount(() => {
		if (may)
			void getConfigFile(ctx.ref).then(
				(c) => (config = c),
				() => undefined
			);
		ctx.extraRefresh = () => void load();
		document.addEventListener('visibilitychange', seen);
	});
	onDestroy(() => {
		ctx.extraRefresh = undefined;
		document.removeEventListener('visibilitychange', seen);
		clearTimeout(timer);
		ctrl?.abort();
		ctrl = undefined;
	});
	$effect(() => {
		void ctx.ref;
		untrack(() => {
			[jobs, runs, once] = [undefined, [], []];
			void load();
		});
	});

	async function act<N extends ActionName>(label: string, name: N, input: Omit<ActionInput<N>, 'service'>, done: string) {
		const end = ctx.begin(label);
		if (!end) return;
		try {
			const out = await sure<{ notice?: string }>(...([name, { service: ctx.ref, ...input }] as Sure));
			const news = await load();
			ctx.say(news || out.notice || done);
		} catch (e) {
			await ctx.fail(e);
		} finally {
			end();
		}
	}
	const settings = (j: CronJob) => ({ name: j.name, schedule: j.schedule, timezone: j.timezone, command: j.command, timeout_s: j.timeout_s, off: !!j.off });
	async function remove(j: CronJob) {
		if (await confirmDialog?.ask({ title: `Remove the job ${j.name}?`, lines: ['Its schedule, its recent runs and their output are deleted. A run that is going now is stopped.'], confirm: 'Remove job', danger: true }))
			await act('Removing the job…', 'cron.remove', { name: j.name }, `${j.name} was removed.`);
	}

	// ---- the job form ----
	let form: Dialog | undefined = $state();
	let was: CronJob | undefined = $state();
	let name = $state('');
	let line: CommandLine = $state({ text: '', shell: true });
	let when = $state(whenOf('0 3 * * *'));
	let zone = $state('');
	let limit = $state('');
	let errs: Record<string, string> = $state({});
	let saving = $state(false);

	function edit(j?: CronJob) {
		was = j;
		name = j?.name ?? '';
		line = lineOf(j?.command);
		when = whenOf(j?.schedule ?? '0 3 * * *');
		zone = j?.timezone ?? (Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
		limit = String(j?.timeout_s ?? 3600);
		errs = {};
		form?.open();
	}
	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (saving) return;
		const command = argvOf(line);
		const schedule = cronOf(when);
		const timeout_s = intField(limit, 10, 86400);
		const bad: Record<string, string> = {};
		if (!name.trim()) bad.name = 'Enter a name.';
		if (!command) bad.command = 'A quote is not closed.';
		else if (!command.length) bad.command = 'Enter the command to run.';
		if (!schedule) bad[when.every === 'custom' ? 'cron' : 'time'] = when.every === 'custom' ? 'Enter a schedule.' : 'Enter a time.';
		if (typeof timeout_s !== 'number') bad.limit = 'Enter a number of seconds from 10 to 86400.';
		errs = bad;
		const first = Object.keys(bad)[0];
		if (first) {
			await tick();
			document.getElementById(`job-${first}`)?.focus();
			return;
		}
		saving = true;
		const n = name.trim();
		// all three were checked above
		const input = { service: ctx.ref, schedule: schedule!, timezone: zone.trim() || 'UTC', command: command!, timeout_s: timeout_s as number, off: !!was?.off };
		try {
			if (was) await sure('cron.update', { ...input, name: was.name, ...(n !== was.name ? { new_name: n } : {}) });
			else await sure('cron.create', { ...input, name: n });
			form?.close();
			await load();
			ctx.say(`${n} is saved.`);
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) await ctx.fail(err);
			else errs = { form: notDone('Not saved: ', err) };
		} finally {
			saving = false;
		}
	}

	// ---- the commands around a deploy ----
	const cur = () => ctx.service;
	let before: CommandLine = $state(lineOf(cur()?.before_deploy?.command));
	let after: CommandLine = $state(lineOf(cur()?.after_deploy?.command));
	let beforeS = $state(String(cur()?.before_deploy?.timeout_s ?? 600));
	let afterS = $state(String(cur()?.after_deploy?.timeout_s ?? 600));
	let dErrs: Record<string, string> = $state({});
	async function saveDeploy(e: SubmitEvent) {
		e.preventDefault();
		const bad: Record<string, string> = {};
		const one = (key: string, l: CommandLine, s: string) => {
			const command = argvOf(l);
			const timeout_s = intField(s, 10, 3600);
			if (!command) bad[key] = 'A quote is not closed.';
			if (command?.length && typeof timeout_s !== 'number') bad[`${key}S`] = 'Enter a number of seconds from 10 to 3600.';
			return command?.length ? { command, timeout_s } : undefined;
		};
		const input = { before: one('before', before, beforeS), after: one('after', after, afterS) };
		dErrs = bad;
		const first = Object.keys(bad)[0];
		if (first) {
			await tick();
			document.getElementById(`dc-${first}`)?.focus();
			return;
		}
		const end = ctx.begin('Saving the commands…');
		if (!end) return;
		try {
			const out = await sure<ServiceChange>('services.set_deploy_commands', { service: ctx.ref, ...input } as ActionInput<'services.set_deploy_commands'>);
			ctx.service = out.service;
			ctx.say(overriddenNotice(out.notice) || 'Saved. The next deploy uses these commands.');
		} catch (err) {
			await ctx.fail(err);
		} finally {
			end();
		}
	}

	// ---- a command run once ----
	let cmd: CommandLine = $state({ text: '', shell: true });
	let cmdErr = $state('');
	async function runOnce(e: SubmitEvent) {
		e.preventDefault();
		const command = argvOf(cmd);
		cmdErr = !command ? 'A quote is not closed.' : command.length ? '' : 'Enter the command to run.';
		if (cmdErr) return document.getElementById('once-command')?.focus();
		await act('Starting…', 'services.run_command', { command: command! }, 'The command was started. Its result shows below when it ends.');
	}

	const columns = [
		{ key: 'job', label: 'Job' },
		{ key: 'when', label: 'When', phone: 'row' },
		{ key: 'last', label: 'Last run', phone: 'row' },
		{ key: 'acts', label: 'Actions', phone: 'actions' }
	];
	const runColumns = (what: string) => [
		{ key: 'job', label: what },
		{ key: 'result', label: 'Result', phone: 'state' },
		{ key: 'at', label: 'Started', phone: 'row' },
		{ key: 'out', label: 'Output', phone: 'row' }
	];
</script>

<ConfirmDialog bind:this={confirmDialog} />
<RunOutput bind:this={output} />

{#snippet result(r: TaskRun)}
	{const m = $derived(runMark(r))}
	<Mark symbol={m.symbol} icon={m.icon} /> {m.word}{#if r.reason}<span class="small">{r.reason}</span>{/if}
{/snippet}

{#if !ctx.service?.static}
<Card id="jobs" title="Scheduled jobs" subpage>
	{#snippet actions()}{#if may && !ctx.changeRefusal}<button type="button" class="primary" onclick={() => edit()}>Add job</button>{/if}{/snippet}
	{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{/if}
	{#if !may}<p class="hint">Adding and changing jobs, the commands around a deploy and one-off commands need an administrator.</p>{/if}
	<p class="hint">Runs a command on a schedule, in its own short-lived copy of the live version, with the same variables, volumes and limits. A job never runs twice at the same time. A failure sends an alert.</p>
	{#if loadError}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the jobs. {loadError} <button type="button" onclick={load}>Try again</button></p>{/if}
	{#if jobs}
		<ResponsiveTable caption="Scheduled jobs of {ctx.name}" hideCaption cardsWhenTight {columns} rows={jobs} rowKey={(j: CronJob) => j.name} rowLabel={(j: CronJob) => j.name} empty={may ? 'No jobs yet. Add one for a nightly cleanup, a report or a sync.' : 'No jobs yet.'}>
			{#snippet phone(j: CronJob)}
				<Line
					about="for {j.name}"
					menu={[
						...(j.running ? [{ label: 'Stop', onpick: () => act('Stopping…', 'cron.stop', { name: j.name }, `${j.name} was told to stop.`) }] : !ctx.noStart ? [{ label: 'Run now', onpick: () => act('Starting…', 'cron.run', { name: j.name }, `${j.name} is running. Its result shows here when it ends.`) }] : []),
						...(may ? [
							{ label: 'Edit', onpick: () => edit(j) },
							{ label: j.off ? 'Turn on' : 'Turn off', onpick: () => act('Saving…', 'cron.update', { ...settings(j), off: !j.off }, `${j.name} is turned ${j.off ? 'on' : 'off'}.`) },
							{ label: 'Remove', danger: true, onpick: () => remove(j) }
						] : [])
					]}
					facts={[scheduleText(j.schedule), j.timezone, j.off ? 'turned off' : j.next_at ? `next ${absolute(j.next_at)}` : '', j.running ? '' : j.last ? `last run ${absolute(j.last.started_at)}` : 'not run yet']}
				>
					{#snippet name()}{j.name}{/snippet}
					{#snippet badge()}{#if j.running}<span><Mark symbol="…" /> Running</span>{:else if j.off}<Badge symbol="○" word="Off" tone="dashed" />{:else if j.last}{@render result(j.last)}{/if}{/snippet}
					{#snippet note()}<code>{lineOf(j.command).text}</code>{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(j: CronJob, key: string)}
				{#if key === 'job'}
					{j.name}<code class="small cmd">{lineOf(j.command).text}</code>
				{:else if key === 'when'}
					{scheduleText(j.schedule)}<span class="small">{j.timezone}</span>
					<span class="small">{j.off ? 'Turned off' : j.next_at ? `Next: ${absolute(j.next_at)}` : ''}</span>
				{:else if key === 'last'}
					{#if j.running}<Mark symbol="…" /> Running{:else if j.last}{@render result(j.last)}<span class="small">{absolute(j.last.started_at)}</span>{:else}Not run yet{/if}
				{:else}
					<span class="acts">
						{#if j.running}
							<button type="button" data-stop="jobs" onclick={() => act('Stopping…', 'cron.stop', { name: j.name }, `${j.name} was told to stop.`)}>Stop<span class="sr"> {j.name}</span></button>
						{:else if !ctx.noStart}
							<button type="button" onclick={() => act('Starting…', 'cron.run', { name: j.name }, `${j.name} is running. Its result shows here when it ends.`)}>Run now<span class="sr">: {j.name}</span></button>
						{/if}
						{#if may}<button type="button" onclick={() => edit(j)}>Edit<span class="sr"> {j.name}</span></button>
						<button type="button" onclick={() => act('Saving…', 'cron.update', { ...settings(j), off: !j.off }, `${j.name} is turned ${j.off ? 'on' : 'off'}.`)}>Turn {j.off ? 'on' : 'off'}<span class="sr"> {j.name}</span></button>
						<button type="button" onclick={() => remove(j)}>Remove<span class="sr"> {j.name}</span></button>{/if}
					</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	{:else if !loadError}<p class="note">Loading the jobs…</p>{/if}
</Card>

{/if}

{#if may}
<Card id="around" title="Before and after a deploy" subpage={!!ctx.service?.static}>
	<form class="fcols" novalidate onsubmit={saveDeploy}>
		<CommandField id="dc-before" label="Before the new version starts (migrations)" bind:line={before} error={dErrs.before} describedby="dc-before-more" hint={`Runs once per deploy, in the new image with the new variables, so it must be safe to run twice.${mark(config, 'deploy.before')}`} />
		<p class="hint" id="dc-before-more">If it fails, the old version keeps serving, but the database may already be changed; after an interruption the next deploy runs it again. {ctx.service?.strategy === 'stop_first' ? 'The old version serves until it is stopped, so the change must work with it until then.' : 'The old version serves while it runs, and for a moment beside the new one, so the change must work with both: add first, remove in a later release.'}</p>
		{#if before.text.trim()}<Field id="dc-beforeS" label="Stop it after (seconds)" bind:value={beforeS} inputmode="numeric" error={dErrs.beforeS} />{/if}
		<CommandField id="dc-after" label="After the new version is live" bind:line={after} error={dErrs.after} hint={`For example warming a cache. If it fails, the new version stays and you get an alert.${mark(config, 'deploy.after')}`} />
		{#if after.text.trim()}<Field id="dc-afterS" label="Stop it after (seconds)" bind:value={afterS} inputmode="numeric" error={dErrs.afterS} />{/if}
		<p class="hint">Leave a command empty for none. A rollback runs neither.</p>
		{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{:else}<div class="actions"><button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>Save commands</button></div>{/if}
	</form>
</Card>
{/if}

{#if runs.length}
	<Card id="runs" title="Recent runs">
		<ResponsiveTable caption="Recent runs of the jobs of {ctx.name}" hideCaption columns={runColumns('Job')} rows={runs} rowKey={(r: TaskRun) => r.id} rowLabel={(r: TaskRun) => `${r.job}, ${absolute(r.started_at)}`} empty="No runs yet.">
			{#snippet phone(r: TaskRun)}
				<Line facts={[absolute(r.started_at), took(r) && `took ${took(r)}`, r.manual && 'by hand', !r.has_output && r.state !== 'running' && 'no output kept']}>
					{#snippet name()}{#if r.has_output}<button type="button" onclick={() => output?.show(ctx.ref, r, r.job ?? 'the job')}>{r.job}<span class="sr">: show output of the run of {absolute(r.started_at)}</span></button>{:else}{r.job}{/if}{/snippet}
					{#snippet badge()}{@render result(r)}{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(r: TaskRun, key: string)}
				{#if key === 'job'}{r.job}{#if r.manual}<span class="small">by hand</span>{/if}
				{:else if key === 'result'}{@render result(r)}
				{:else if key === 'at'}{absolute(r.started_at)}{#if took(r)}<span class="small">took {took(r)}</span>{/if}
				{:else if r.has_output}<button type="button" onclick={() => output?.show(ctx.ref, r, r.job ?? 'the job')}>Show output<span class="sr"> of {r.job}, {absolute(r.started_at)}</span></button>
				{:else if r.state !== 'running'}<span class="small">None kept</span>{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>
{/if}

{#if may && !ctx.service?.static}
<Card id="once" title="Run a command once" subpage>
	<form novalidate class="once" onsubmit={runOnce}>
		<p class="hint">Runs in its own short-lived copy of the live version, with the same variables, volumes and limits. Nothing can be typed into it. It is stopped after one hour.</p>
		<CommandField id="once-command" label="Command to run" bind:line={cmd} error={cmdErr} hint="For example: npm run migrate" />
		{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{:else}<div class="actions"><button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>Run command</button></div>{/if}
	</form>
	{#if once.length}
		<ResponsiveTable caption="Commands run once in {ctx.name}" columns={runColumns('Command')} rows={once} rowKey={(r: OneOff) => r.id} rowLabel={(r: OneOff) => lineOf(r.command).text} empty="None yet.">
			{#snippet phone(r: OneOff)}
				<Line facts={[absolute(r.started_at), took(r) && `took ${took(r)}`, !r.has_output && r.state !== 'running' && 'no output kept']}>
					{#snippet name()}{#if r.has_output}<button type="button" onclick={() => output?.show(ctx.ref, r, lineOf(r.command).text)}><code>{lineOf(r.command).text}</code><span class="sr">: show output of the run of {absolute(r.started_at)}</span></button>{:else}<code>{lineOf(r.command).text}</code>{/if}{/snippet}
					{#snippet badge()}{@render result(r)}{/snippet}
					{#snippet action()}{#if r.state === 'running'}<button type="button" class="line-button" data-stop="once" onclick={() => act('Stopping…', 'services.command_stop', { run: r.id }, 'The command was told to stop.')}>Stop<span class="sr"> {lineOf(r.command).text}</span></button>{/if}{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(r: OneOff, key: string)}
				{#if key === 'job'}<code class="cmd">{lineOf(r.command).text}</code>
				{:else if key === 'result'}{@render result(r)}
				{:else if key === 'at'}{absolute(r.started_at)}{#if took(r)}<span class="small">took {took(r)}</span>{/if}
				{:else if r.state === 'running'}<button type="button" data-stop="once" onclick={() => act('Stopping…', 'services.command_stop', { run: r.id }, 'The command was told to stop.')}>Stop<span class="sr"> {lineOf(r.command).text}</span></button>
				{:else if r.has_output}<button type="button" onclick={() => output?.show(ctx.ref, r, lineOf(r.command).text)}>Show output<span class="sr"> of {lineOf(r.command).text}, {absolute(r.started_at)}</span></button>
				{:else}<span class="small">None kept</span>{/if}
			{/snippet}
		</ResponsiveTable>
	{/if}
</Card>
{/if}

<Dialog bind:this={form} title={was ? `Edit ${was.name}` : 'Add a scheduled job'}>
	<form novalidate onsubmit={save}>
		{#if errs.form}<p class="error" role="alert">{errs.form}</p>{/if}
		<Field id="job-name" label="Name" bind:value={name} error={errs.name} hint="Small letters, digits and -, for example nightly-cleanup." />
		<CommandField id="job-command" label="Command" bind:line error={errs.command} hint="For example: node scripts/cleanup.js" />
		<div class="field">
			<label for="job-every">Runs</label>
			<select id="job-every" bind:value={when.every}>
				<option value="five">Every 5 minutes</option>
				<option value="quarter">Every 15 minutes</option>
				<option value="hour">Every hour</option>
				<option value="day">Every day</option>
				<option value="week">Every week</option>
				<option value="month">Every month, on the 1st</option>
				<option value="custom">Custom (cron)</option>
			</select>
		</div>
		{#if when.every === 'week'}
			<div class="field">
				<label for="job-day">Day</label>
				<select id="job-day" bind:value={when.day}>{#each DAYS as d, i (d)}<option value={String(i)}>{d}</option>{/each}</select>
			</div>
		{/if}
		{#if when.every === 'custom'}
			<Field id="job-cron" label="Schedule" bind:value={when.cron} error={errs.cron} hint="Five fields: minute, hour, day of month, month, day of week. For example */10 * * * *" />
		{:else if ['day', 'week', 'month'].includes(when.every)}
			<Field id="job-time" label="Time" type="time" bind:value={when.time} error={errs.time} />
		{/if}
		<Field id="job-zone" label="Timezone" bind:value={zone} hint="For example Europe/Berlin or UTC." />
		<Field id="job-limit" label="Stop it after (seconds)" bind:value={limit} inputmode="numeric" error={errs.limit} hint="3600 is one hour. A run that takes longer is stopped and counts as failed." />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={saving ? 'true' : undefined}>{saving ? 'Saving…' : was ? 'Save job' : 'Add job'}</button>
			<button type="button" onclick={() => form?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.once {
		margin-bottom: 1rem;
	}
	.cmd {
		overflow-wrap: anywhere;
		font-weight: 400;
	}
</style>
