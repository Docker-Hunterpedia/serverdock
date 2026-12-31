<script lang="ts">
	import { overriddenNotice } from './configfile';
	import { unlessLost } from './labels';
	import StatusIcon from './StatusIcon.svelte';
	// Service > Settings > Resources (plan 0005 step 14): the memory and CPU limits and the no-new-privileges switch.
	// The host's totals come from system.docker; they are a convenience, and the server checks the limits again at
	// save and at deploy. A limit left empty is removed (services.set_resources takes the complete set).
	import { tick, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import Alerts from './Alerts.svelte';
	import { focusStatus } from './focus';
	import GuideLink from './GuideLink.svelte';
	import { docUrl } from './site';
	import Field from './Field.svelte';
	import { cpusText, memoryWarnings, mutationMessage, type DockerInfo, type ServiceChange, type SetResourcesInput } from './services';
	import { parseCpus, parseMemory } from './mounts';
	import type { ServiceCtx } from './servicectx.svelte';

	let { ctx, docker, from }: { ctx: ServiceCtx; docker: DockerInfo | undefined; from: (key: string) => string } = $props();
	const first = untrack(() => ctx.service!);

	let mem = $state(first.memory_mb ? String(first.memory_mb) : '');
	let cpu = $state(first.cpus_milli ? cpusText(first.cpus_milli) : '');
	let nnp = $state(!!first.no_new_privileges);
	let errors: Record<string, string> = $state({});
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	/** Saved, and the live deploy does not run it yet: Deploy now is offered. */
	let offer = $state(false);
	let alerts: Alerts | undefined = $state();

	// Not while a save waits or after one failed: the old warning would be read out again with the region (plan 0067).
	const used = $derived((busy && !status) || summary ? undefined : memoryWarnings(ctx.service)[0]);

	const hostMB = $derived(docker?.available || docker?.mem_total_mb ? docker?.mem_total_mb : undefined);
	const hostCpus = $derived(docker?.ncpu);
	const memHint = $derived(`Empty means no limit. ${hostMB ? `This server has ${hostMB.toLocaleString('en-US')} MB in total. ` : ''}At least 32 MB.`);
	const cpuHint = $derived(`Empty means no limit. Steps of 0.05, for example 0.5 for half a CPU.${hostCpus ? ` This server has ${hostCpus} ${hostCpus === 1 ? 'CPU' : 'CPUs'}.` : ''}`);

	const LABELS: Record<string, string> = { mem: 'Memory limit', cpu: 'CPU limit' };

	async function fail(text: string, errs: Record<string, string>) {
		errors = errs;
		summary = text;
		links = Object.keys(errs).map((k) => ({ id: `r-${k}`, text: `${LABELS[k]}: ${errs[k]}` }));
		status = '';
		await tick();
		alerts?.focus();
	}
	function clear(e: Event) {
		const k = ((e.target as HTMLElement | null)?.id ?? '').replace(/^r-/, '');
		if (k in errors) {
			const { [k]: _gone, ...rest } = errors;
			errors = rest;
		}
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !ctx.idle()) return;
		status = '';
		offer = false;
		const errs: Record<string, string> = {};
		const m = parseMemory(mem, hostMB);
		const c = parseCpus(cpu, hostCpus);
		if (m.error) errs.mem = m.error;
		if (c.error) errs.cpu = c.error;
		if (Object.keys(errs).length) {
			const n = Object.keys(errs).length;
			await fail(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`, errs);
			return;
		}
		// no_new_privileges is always sent: the server treats the set as complete.
		const input: SetResourcesInput = { service: ctx.ref, no_new_privileges: nnp, ...(m.value ? { memory_mb: m.value } : {}), ...(c.milli ? { cpus_milli: c.milli } : {}) };
		busy = true;
		errors = {};
		summary = null;
		links = [];
		try {
			const out = await runAction<ServiceChange>('services.set_resources', input);
			ctx.service = out.service;
			const parts = [m.value ? `memory ${m.value.toLocaleString('en-US')} MB` : 'no memory limit', c.milli ? `CPU ${cpusText(c.milli)}` : 'no CPU limit', `no new privileges ${nnp ? 'on' : 'off'}`];
			status = overriddenNotice(out.notice) || `Saved. The limits apply at the next deploy: ${parts.join(', ')}.`;
			// Deploy now has something to apply unless the file wins over all that changed.
			offer = !overriddenNotice(out.notice) || overriddenNotice(out.notice).includes('The other changes apply at the next deploy.');
			await ctx.load(false);
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await ctx.fail(err);
				return;
			}
			const msg = mutationMessage(err).replace(/^[a-z_.]+:\s*/i, '');
			if (err.status === 400 && /memory/i.test(msg)) await fail('The limits were not saved. Fix the field below and try again.', { mem: msg });
			else if (err.status === 400 && /cpu/i.test(msg)) await fail('The limits were not saved. Fix the field below and try again.', { cpu: msg });
			else await fail(unlessLost(err.code, 'Nothing was saved: ', msg), {});
		} finally {
			busy = false;
		}
	}

	async function deployNow() {
		await ctx.deployNow();
		if (ctx.error) return;
		offer = false;
		await focusStatus();
	}
</script>

<section aria-labelledby="h-resources">
	<h2 id="h-resources" tabindex="-1">Resources</h2>
	<p class="note">Changes are saved now and used by the next deploy.</p>
	<p><GuideLink href={docUrl('guides/why-a-deploy-failed/#a-limit-below-what-the-app-used')} about="a limit below what the app used" /></p>
	<Alerts error={summary} {links} {status} warning={used} warningId="r-used" bind:this={alerts} />
	{#if offer}
		{#if !ctx.noStart}<p class="deploy-now"><button type="button" class="primary" onclick={deployNow} aria-disabled={ctx.busy ? 'true' : undefined}>Deploy now</button></p>{/if}
	{/if}
	<form novalidate onsubmit={save} oninput={clear}>
		<Field id="r-mem" label="Memory limit (MB)" bind:value={mem} inputmode="numeric" error={errors.mem} hint={memHint + from('app.memory')} describedby={mem.trim() === '' ? 'r-nomem' : used ? 'r-used' : undefined} />
		<Field id="r-cpu" label="CPU limit (CPUs)" bind:value={cpu} inputmode="decimal" error={errors.cpu} hint={cpuHint + from('app.cpus')} />
		{#if mem.trim() === ''}
			<p id="r-nomem" class="hint warn-line">
				<StatusIcon name="warn" />
				With no memory limit, one app that uses too much memory can make the kernel kill other processes on this server, including ServerDock. A limit stops only that app.
			</p>
		{/if}
		<div class="switch">
			<label class="chk"><input type="checkbox" role="switch" id="r-nnp" aria-describedby="r-nnp-h" bind:checked={nnp} /> <span>No new privileges <span aria-hidden="true" class="state">: {nnp ? 'On' : 'Off'}</span></span></label>
		</div>
		<p id="r-nnp-h" class="hint indent">
			Stops processes in the container from gaining more privileges, for example through setuid programs. Off by default: some images start as root and then switch users, and need it off.
		</p>
		<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save resources'}</button></div>
	</form>
</section>

<style>
	.warn-line {
		border-left: 4px solid var(--field);
		padding-left: 0.75rem;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.state {
		font-weight: 700;
	}
	.indent {
		margin-left: 1.75rem;
	}
	.deploy-now {
		margin: 0 0 1rem;
	}
</style>
