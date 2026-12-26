<script lang="ts">
	// Service > Settings > Copies and workers (plan 0043 A): the copies of the app and the extra processes beside it.
	// Saved now, used by the next deploy (services.set_processes takes the complete list).
	import { tick, untrack } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from './api';
	import Alerts from './Alerts.svelte';
	import CommandField from './CommandField.svelte';
	import { overriddenNotice } from './configfile';
	import Field from './Field.svelte';
	import { focusStatus } from './focus';
	import { unlessLost } from './labels';
	import { parseCpus, parseMemory } from './mounts';
	import { liveWords, memoryWarning, shapeWords } from './processes';
	import type { ServiceCtx } from './servicectx.svelte';
	import { cpusText, mutationMessage, type DockerInfo, type ServiceChange } from './services';
	import { argvOf, lineOf, type CommandLine } from './tasks';

	/** `reason` sets the words of the page's code dialog: the server asks for a fresh code for a new or changed command
	 *  of an app with a folder of the server, as for its start command. */
	let { ctx, docker, reason, from }: { ctx: ServiceCtx; docker: DockerInfo | undefined; reason: (why: string) => void; from: (key: string) => string } = $props();
	const first = untrack(() => ctx.service!);

	type Worker = { key: number; name: string; line: CommandLine; copies: string; mem: string; cpu: string; health: { kind: string; timeout_s: number; passes: number } };
	let key = 0;
	const rowOf = (p?: NonNullable<typeof first.processes>[number]): Worker => ({
		key: ++key,
		name: p?.name ?? '',
		line: p ? lineOf(p.command) : { text: '', shell: true },
		copies: String(p?.replicas ?? 1),
		mem: p?.memory_mb ? String(p.memory_mb) : '',
		cpu: p?.cpus_milli ? cpusText(p.cpus_milli) : '',
		health: p?.health ?? { kind: 'running', timeout_s: 60, passes: 3 }
	});

	let copies = $state(String(first.replicas ?? 1));
	let workers: Worker[] = $state((first.processes ?? []).map(rowOf));
	let errors: Record<string, string> = $state({});
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	/** The server's own memory warning, from the last save. */
	let said = $state('');
	let busy = $state(false);
	let offer = $state(false);
	let alerts: Alerts | undefined = $state();

	const svc = $derived(ctx.service!);
	const hostMB = $derived(docker?.mem_total_mb);
	const remote = $derived(!!svc.server && svc.server !== 'local');
	const warning = $derived(said || (remote ? '' : memoryWarning(svc, hostMB)));
	const running = $derived(svc.instances?.length ? liveWords(svc.instances) : '');
	const waiting = $derived(!!ctx.live && !!svc.pending_changes?.some((c) => c === 'copies' || c === 'processes'));
	const writable = $derived((svc.volumes ?? []).some((m) => !m.read_only));
	const id = (k: number, f: string) => `w${k}-${f}`;

	async function add() {
		const w = rowOf();
		workers.push(w);
		status = '';
		await tick();
		document.getElementById(id(w.key, 'name'))?.focus();
	}
	async function remove(w: Worker, i: number) {
		workers.splice(i, 1);
		errors = {};
		summary = null;
		links = [];
		status = `Worker ${w.name.trim() || i + 1} is taken off the form. Save to remove it.`;
		await tick();
		document.getElementById('p-add')?.focus();
	}

	const count = (t: string) => (/^\d+$/.test(t.trim()) && +t >= 1 && +t <= 10 ? +t : undefined);

	async function fail(text: string, errs: Record<string, string>, labels: Record<string, string> = {}) {
		errors = errs;
		summary = text;
		links = Object.keys(errs).map((k) => ({ id: k, text: `${labels[k]}: ${errs[k]}` }));
		status = '';
		await tick();
		alerts?.focus();
	}

	/** The result is at the top of the section and Save at its foot: the keyboard and the reading go to the result. */
	async function say(text: string) {
		status = text;
		await tick();
		alerts?.focusStatus();
	}

	/** A refusal that names a worker, at that worker's field and in the form's words. */
	async function refused(msg: string, code: string) {
		const words = msg.replace(/\bmemory_mb\b/g, 'the memory limit').replace(/\bcpus_milli\b/g, 'the CPU limit');
		const [, name, what] = /^process (\S+): (.*)$/s.exec(words) ?? [];
		const w = workers.find((x) => x.name.trim() === name);
		if (!w) return fail(unlessLost(code, 'Nothing was saved: ', words), {});
		const [field, label] = /memory/i.test(what) ? ['mem', 'memory limit'] : /CPU/i.test(what) ? ['cpu', 'CPU limit'] : /cop(y|ies)/i.test(what) ? ['copies', 'copies'] : /health|name/i.test(what) ? ['name', 'name'] : ['cmd', 'command'];
		await fail('Nothing was saved. Fix the field below and try again.', { [id(w.key, field)]: what }, { [id(w.key, field)]: `Worker ${name}, ${label}` });
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !ctx.idle()) return;
		status = '';
		offer = false;
		const errs: Record<string, string> = {};
		const labels: Record<string, string> = {};
		const bad = (at: string, label: string, text: string) => {
			errs[at] = text;
			labels[at] = label;
		};
		const web = count(copies);
		if (!web) bad('p-copies', 'Copies of the app', 'Enter a number from 1 to 10.');
		const processes = workers.map((w, i) => {
			const who = `Worker ${w.name.trim() || i + 1}`;
			const name = w.name.trim();
			if (!/^[a-z][a-z0-9-]{0,19}$/.test(name) || name === 'web') bad(id(w.key, 'name'), `${who}, name`, '1 to 20 lowercase letters, digits and -, starting with a letter. “web” is the app itself.');
			const command = argvOf(w.line);
			if (!command) bad(id(w.key, 'cmd'), `${who}, command`, 'A quote is not closed.');
			else if (!command.length) bad(id(w.key, 'cmd'), `${who}, command`, 'Enter the command this worker runs.');
			const replicas = count(w.copies);
			if (!replicas) bad(id(w.key, 'copies'), `${who}, copies`, 'Enter a number from 1 to 10.');
			const m = parseMemory(w.mem, hostMB);
			if (m.error) bad(id(w.key, 'mem'), `${who}, memory limit`, m.error);
			const c = parseCpus(w.cpu, docker?.ncpu);
			if (c.error) bad(id(w.key, 'cpu'), `${who}, CPU limit`, c.error);
			return { name, command: command ?? [], replicas: replicas ?? 1, ...(m.value ? { memory_mb: m.value } : {}), ...(c.milli ? { cpus_milli: c.milli } : {}), health: w.health };
		});
		const n = Object.keys(errs).length;
		if (n) return fail(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`, errs, labels);
		busy = true;
		errors = {};
		summary = null;
		links = [];
		try {
			reason(`to change a worker's command: ${ctx.ref} uses a folder of the server, which that command can read and write`);
			const out = await withStepUp(() => runAction<ServiceChange & { notice?: string }>('services.set_processes', { service: ctx.ref, replicas: web, processes }));
			ctx.service = out.service;
			const [done, warn] = (out.notice || 'Saved. Redeploy to use it.').split(' Warning: ');
			said = warn ?? '';
			offer = !!ctx.live;
			await ctx.load(false);
			await say(overriddenNotice(done) || (ctx.live ? `${done} Saved for the next deploy: ${shapeWords(out.service)}.` : `Saved. The first deploy uses it: ${shapeWords(out.service)}.`));
		} catch (err) {
			// The code was not given: what was typed stays.
			if (err instanceof Cancelled) return say('Cancelled. Nothing was saved.');
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) return void (await ctx.fail(err));
			await refused(mutationMessage(err).replace(/^[a-z_.]+:\s*/i, ''), err.code);
		} finally {
			busy = false;
		}
	}

	async function redeploy() {
		await ctx.deployNow();
		if (ctx.error) return;
		offer = false;
		// The button is gone: focus goes to what the page says about the deploy.
		await focusStatus();
	}
</script>

<section aria-labelledby="h-processes">
	<h2 id="h-processes" tabindex="-1">Copies and workers</h2>
	<p class="note">A copy is one more container running the same app: the copies share the visitors, and if one stops the others keep answering.</p>
	<p class="note">A worker is a second program from the same image that runs beside the app, for example to work through a queue; it gets no visitors.</p>
	<p class="note" data-testid="processes-now">
		{#if running}Running now: {running}.{' '}{/if}{#if waiting}Saved for the next deploy: {shapeWords(svc)}. The running version does not use this yet.{:else}Changes are saved now and used by the next deploy.{/if}
	</p>
	<Alerts error={summary} {links} {status} bind:this={alerts} />
	{#if offer}
		{#if !ctx.noStart}<p><button type="button" class="primary" onclick={redeploy} aria-disabled={ctx.busy ? 'true' : undefined}>Redeploy now</button></p>{/if}
	{/if}
	{#if warning}<p class="hint warn-line" data-testid="memory-warning">Warning: {warning}.</p>{/if}
	<form novalidate onsubmit={save}>
		<Field id="p-copies" label="Copies of the app (web)" bind:value={copies} inputmode="numeric" error={errors['p-copies']} hint={`1 to 10. A copy that runs but does not answer still gets requests.${from('app.replicas')}`} />
		{#each workers as w, i (w.key)}
			<fieldset>
				<legend>Worker {i + 1}{w.name.trim() ? `: ${w.name.trim()}` : ''}</legend>
				<Field id={id(w.key, 'name')} label="Name" bind:value={w.name} autocomplete="off" maxlength={20} error={errors[id(w.key, 'name')]} />
				<CommandField id={id(w.key, 'cmd')} label="Command" bind:line={w.line} error={errors[id(w.key, 'cmd')]} hint={from(`processes.${w.name}.command`).trim()} />
				<Field id={id(w.key, 'copies')} label="Copies" bind:value={w.copies} inputmode="numeric" error={errors[id(w.key, 'copies')]} hint={from(`processes.${w.name}.replicas`).trim()} />
				<Field id={id(w.key, 'mem')} label="Memory limit (MB)" bind:value={w.mem} inputmode="numeric" error={errors[id(w.key, 'mem')]} hint="Empty means no limit." />
				<Field id={id(w.key, 'cpu')} label="CPU limit (CPUs)" bind:value={w.cpu} inputmode="decimal" error={errors[id(w.key, 'cpu')]} hint="Empty means no limit." />
				<button type="button" onclick={() => remove(w, i)}>Remove worker<span class="sr"> {w.name.trim() || i + 1}</span></button>
			</fieldset>
		{/each}
		<p class="hint">With blue-green deploys the old and the new version, workers included, run side by side for a short while. A worker that must never run twice needs the stop-first strategy. A rollback runs the copies and workers saved here, not the ones that version had.</p>
		{#if writable}<p class="hint">This app has a volume it writes to, so the app and each worker can have 1 copy only.</p>{/if}
		<div class="actions">
			{#if workers.length < 5}<button type="button" id="p-add" onclick={add}>Add a worker</button>{/if}
			{#if !ctx.changeRefusal}<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save copies and workers'}</button>{/if}
		</div>
		{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{/if}
	</form>
</section>

<style>
	fieldset {
		min-width: 0;
	}
	.warn-line {
		border-left: 4px solid var(--field);
		padding-left: 0.75rem;
	}
</style>
