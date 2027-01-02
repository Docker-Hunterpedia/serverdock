<script lang="ts">
	// "Check everything" (plan 0049 S5 and S6): what the server found, with what the panel itself knows about its version,
	// its backup, its apps and its domains, a button where a button helps, and the two repairs.
	import { afterRunning } from '../../../../../lib/host/run.svelte';
	import { onDestroy } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { actionCall, ApiError, runAction, type ActionName } from '../../../../../lib/api';
	import type { components } from '../../../../../lib/api-types';
	import { hostStatus } from '../../../../../lib/hostupdates';
	import HostRun, { type Run } from '../../../../../lib/host/HostRun.svelte';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import type { CheckLine, Follow, HostCheck } from '../../../../../lib/host/jobs';
	import { repairPackages, repairServerDock } from '../../../../../lib/host/repair';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { listServices, loadErrorMessage } from '../../../../../lib/services';
	import { absolute } from '../../../../../lib/time';

	type S = components['schemas'];
	type State = 'ok' | 'warning' | 'problem' | 'unknown';
	type Line = { id: string; group: string; title: string; state: State; detail: string; advice?: string; command?: string; link?: { href: string; label: string }; run?: Run };
	const GROUPS = [
		['serverdock', 'ServerDock'],
		['docker', 'Docker and apps'],
		['network', 'Network'],
		['security', 'Security'],
		['disk', 'Disk and services'],
		['server', 'Server']
	];
	const WORD: Record<State, string> = { ok: 'OK', warning: 'Warning', problem: 'Problem', unknown: 'Unknown' };
	const base = '/servers/local';

	let out: HostCheck | undefined = $state();
	let own: Line[] = $state([]);
	let at = $state('');
	let error = $state('');
	let checking = $state(false);
	let run: HostRun | undefined = $state();
	let ctrl: AbortController | undefined;
	let left = false;
	onDestroy(() => {
		left = true;
		ctrl?.abort();
	});

	const states = ['ok', 'warning', 'problem', 'unknown'];
	const fromServer = (l: CheckLine): Line => {
		const line: Line = { ...l, state: (states.includes(l.state) ? l.state : 'unknown') as State, group: GROUPS.some((g) => g[0] === l.group) ? l.group : 'server' };
		const f = l.fix;
		if (!f) return line;
		// Installing and restarting are asked and followed on their own tab, which finds its way back after a restart.
		if (f.action === 'host.updates_upgrade') return { ...line, link: { href: `${base}/updates`, label: 'See updates' } };
		if (f.action === 'host.reboot') return { ...line, link: { href: `${base}/updates?restart`, label: 'Restart server' } };
		if (f.action === 'host.repair_serverdock') return { ...line, run: repairServerDock(out?.repair, again) };
		if (f.action === 'host.repair_packages') return { ...line, run: repairPackages(again) };
		return {
			...line,
			run: {
				title: `Fix “${l.title}” on this server?`,
				happens: f.does,
				keeps: 'Volumes and databases are not changed.',
				confirm: `Fix ${l.title}`,
				code: f.code ? 'recent' : undefined,
				ask: f.action !== 'host.updates_check',
				doing: `Fixing “${l.title}”`,
				steps: [
					{
						label: f.does.replace(/\.$/, ''),
						go: async () => {
							const { job } = await runAction<{ job: number }>(...actionCall(f.action as ActionName, f.input ?? {}));
							return f.action === 'host.updates_check' ? { follow: followUpdates(job) } : { job };
						}
					}
				],
				done: 'Done. Everything is checked again.',
				onend: again
			}
		};
	};
	/** The jobs of the system updates are told by their own status. */
	const followUpdates =
		(id: number): Follow =>
		async (signal) => {
			const j = (await hostStatus(signal)).job;
			if (!j || j.id < id || j.state === 'queued') return { state: 'queued' };
			if (j.state === 'running') return { state: 'running' };
			return j.state === 'succeeded' ? { state: 'done' } : { state: 'failed', text: j.error || 'The server did not say why.' };
		};

	/** What the panel knows itself. A part that cannot be read is "Unknown", never left out. */
	async function panelLines(signal: AbortSignal): Promise<Line[]> {
		const unread = (id: string, group: string, title: string) => (): Line => ({ id, group, title, state: 'unknown', detail: 'It could not be read.' });
		const gone = (e: unknown) => {
			if (e instanceof ApiError && e.status === 401) throw e;
		};
		const guard = <T,>(p: Promise<T>, ok: (v: T) => Line[], no: () => Line[]) =>
			p.then(ok, (e) => {
				gone(e);
				return no();
			});
		const parts = await Promise.all([
			guard(
				runAction<S['SystemMaintenanceOutput']>('system.maintenance', {}, signal),
				(m): Line[] => {
					const u = m.update;
					const b = m.backup;
					const last = b.last;
					return [
						{ id: 'version', group: 'serverdock', title: 'Version', state: u.newer ? 'warning' : u.checked_at ? 'ok' : 'unknown', detail: u.newer ? `ServerDock ${u.latest} is available; ${u.current} is running.` : u.checked_at ? `ServerDock ${u.current} is running, and it is the newest.` : `ServerDock ${u.current} is running. Whether a newer one exists was not checked yet.`, link: u.newer || !u.checked_at ? { href: '/settings/updates', label: 'See the update' } : undefined },
						{
							id: 'backup',
							group: 'serverdock',
							title: 'Backup of ServerDock',
							state: !b.newest ? 'warning' : last?.outcome === 'failed' || b.stale || b.local_only ? 'warning' : 'ok',
							detail: `${!b.newest ? 'There is no backup of ServerDock yet.' : `The newest is from ${absolute(b.newest)}.`}${last?.outcome === 'failed' ? ` The last one failed: ${last.message}` : ''}${b.newest && b.local_only ? ' It is stored only on this server.' : ''}`,
							link: !b.newest || last?.outcome === 'failed' || b.stale || b.local_only ? { href: '/settings/backups', label: 'Open backups' } : undefined
						}
					];
				},
				() => [unread('version', 'serverdock', 'Version')(), unread('backup', 'serverdock', 'Backup of ServerDock')()]
			),
			guard(
				listServices(signal),
				(list): Line[] => {
					const here = (list ?? []).filter((s) => s.server === 'local');
					const bad = here.filter((s) => s.state === 'exited' || s.state === 'missing' || s.state === 'restarting');
					return [{ id: 'apps', group: 'docker', title: 'Apps', state: bad.length ? 'problem' : 'ok', detail: !here.length ? 'No app is on this server yet.' : bad.length ? `Not running as they should: ${bad.map((s) => s.service).join(', ')}.` : 'No app has exited or keeps restarting.', link: bad.length ? { href: '/projects', label: 'Open projects' } : undefined }];
				},
				() => [unread('apps', 'docker', 'Apps')()]
			),
			guard(
				runAction<S['DomainsListOutput']>('domains.list', {}, signal),
				(d): Line[] => {
					const off = d.domains.flatMap((x) => (x.records ?? []).filter((r) => r.state === 'missing' || r.state === 'changed_outside').map(() => x.name));
					const names = [...new Set(off)];
					return [{ id: 'dns', group: 'network', title: 'DNS records', state: names.length ? 'warning' : 'ok', detail: !d.domains.length ? 'No domain is set.' : names.length ? `Missing or changed outside ServerDock: ${names.join(', ')}.` : 'Each record ServerDock made is as it made it.', link: names.length ? { href: '/domains', label: 'Open domains' } : undefined }];
				},
				() => [unread('dns', 'network', 'DNS records')()]
			)
		]);
		const v6 = srv.s?.app_ipv6;
		if (v6?.on || v6?.reason) parts.push([{ id: 'ipv6', group: 'network', title: 'IPv6 for apps', state: v6.on && !v6.warning ? 'ok' : 'warning', detail: v6.on ? (v6.warning ?? 'Apps can call out over IPv6.') : `Off, although it was asked for: ${v6.reason}` }]);
		return parts.flat();
	}

	async function check() {
		if (checking) return;
		checking = true;
		error = '';
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		// One that fails does not take the other with it: what the panel knows itself is shown also then.
		const [h, mine] = await Promise.allSettled([runAction<HostCheck>('host.check', {}, c.signal), panelLines(c.signal)]);
		if (c !== ctrl) return;
		if (mine.status === 'fulfilled') own = mine.value;
		if (h.status === 'fulfilled') {
			out = h.value;
			at = h.value.at;
		}
		// What could not be read is said, and of each part what is shown in its place.
		const why = async (e: unknown) => (e instanceof ApiError ? ((await loadErrorMessage(e)) ?? '') : 'Could not be read.');
		if (h.status === 'rejected') error = `${await why(h.reason)} ${out ? 'What you see of the server is from the check before.' : 'The server could not be checked: below is only what ServerDock knows itself.'}`;
		if (mine.status === 'rejected') error = `${error || (await why(mine.reason))} ServerDock’s own lines could not be read: ${own.length ? 'they are from the check before.' : 'they are missing.'}`;
		if (c === ctrl) checking = false;
	}
	const again = () => void (left || check());
	const on = $derived(srv.jobs?.state === 'on');
	let first = true;
	$effect(() => {
		if (!on || !first) return;
		first = false;
		void check();
	});

	const lines = $derived([...own, ...(out?.lines ?? []).map(fromServer)]);
	// Without the server's own answer no number would be true.
	const count = (s: State) => (out ? String(lines.filter((l) => l.state === s).length) : error ? 'Unknown' : '…');
	const ORDER: Record<State, number> = { problem: 0, warning: 1, unknown: 2, ok: 3 };
	const inGroup = (id: string) => lines.filter((l) => l.group === id).sort((a, b) => ORDER[a.state] - ORDER[b.state]);
	const nothing = $derived(out?.repair.known && out.repair.differs.length === 0);
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(again));
</script>

<svelte:head><title>Check everything · This server · ServerDock</title></svelte:head>

<JobsGate>
	<div class="top">
		<div>
			<h2>Check everything</h2>
			<p class="sub" role="status">{checking ? 'Checking…' : at ? `Checked ${absolute(at)}` : ''}</p>
		</div>
		<button type="button" class="primary" onclick={check} aria-disabled={checking ? 'true' : undefined}>Check again</button>
	</div>
	<div role="alert">{#if error}<p><StatusIcon name="error" /> {error}</p>{/if}</div>

	<ul class="counts" role="list" data-testid="check-counts">
		<li><span class={['dot', { bad: lines.some((l) => l.state === 'problem') }]} aria-hidden="true"></span><span>Problems</span> <b>{count('problem')}</b></li>
		<li><span class="dot" aria-hidden="true"></span><span>Warnings</span> <b>{count('warning')}</b></li>
		<li><span aria-hidden="true">◌</span><span>Unknown</span> <b>{count('unknown')}</b></li>
		<li><span class={['dot', { ok: lines.some((l) => l.state === 'ok') }]} aria-hidden="true"></span><span>OK</span> <b>{count('ok')}</b></li>
	</ul>

	<!-- Columns, not a grid: the cards keep their order and none leaves a hole beside it. -->
	<div class="columns" aria-busy={checking}>
		{#each GROUPS as [id, title] (id)}
			{const list = $derived(inGroup(id))}
			{#if list.length}
				<Card id="check-{id}" {title} landmark={false}>
					<ul class="list" role="list">
						{#each list as l (l.id)}
							<li data-state={l.state}>
								<span class="ic">{#if l.state === 'unknown'}<span aria-hidden="true">◌</span>{:else}<StatusIcon name={l.state === 'ok' ? 'ok' : l.state === 'warning' ? 'warn' : 'error'} />{/if}</span>
								<span class="what">
									<b>{l.title}</b> <span class="word">{WORD[l.state]}</span>
									<span class="text">{l.detail}{l.advice ? ` ${l.advice}` : ''}</span>
									{#if l.command}<span class="text">On the server: <code>{l.command}</code></span>{/if}
								</span>
								{#if l.link}<a class="button line-button" href={l.link.href}>{l.link.label}<span class="sr">, for {l.title}</span></a>
								{:else if l.run}{const r = $derived(l.run)}<button type="button" class="line-button" onclick={() => run?.ask(r)}>Fix<span class="sr"> {l.title}</span></button>{/if}
							</li>
						{/each}
					</ul>
				</Card>
			{/if}
		{/each}
		<Card id="repair" title="Repairs" landmark={false}>
			<div class="textrow">
				<div class="note">
					<b>Repair ServerDock</b><br />Checks its files against the signed release and puts back what changed.
					{#if nothing}<br />Every file is as the signed release has it.
					{:else if out && !out.repair.known}<br />The files could not be compared at this check.
					{:else if out?.repair.differs.length}<br />Different now: {out.repair.differs.map((d) => d.text).join(', ')}.{/if}
					{#if out?.repair.foreign.length}<br /><StatusIcon name="warn" /> Not written by ServerDock, so a repair does not touch {out.repair.foreign.length === 1 ? 'it' : 'them'}: {out.repair.foreign.map((d) => d.text).join(', ')}.{out.repair.blocked ? ' Until it is moved away on the server, nothing is repaired.' : ''}{/if}
				</div>
				<button type="button" onclick={() => run?.ask(repairServerDock(out?.repair, again))}>Repair ServerDock</button>
			</div>
			<div class="textrow second">
				<div class="note"><b>Repair interrupted system update</b><br />Finishes an update that a restart or a lost connection stopped.{#if out?.packages === 'ok'}<br />No package is half installed now.{/if}</div>
				<button type="button" onclick={() => run?.ask(repairPackages(again))}>Repair update</button>
			</div>
		</Card>
	</div>
</JobsGate>
<HostRun bind:this={run} />

<style>
	.top {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1rem;
	}
	.top h2,
	.top .sub {
		margin: 0;
	}
	.columns {
		columns: 25rem 2;
		column-gap: 1.125rem;
	}
	.columns > :global(.panel) {
		margin: 0 0 1.125rem;
		break-inside: avoid;
	}
	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.list li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.list li:first-child {
		padding-top: 0;
	}
	.list li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.ic {
		align-self: start;
		line-height: 1.5;
	}
	.word {
		padding-left: 0.375rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.text {
		display: block;
		color: var(--muted);
	}
	.second {
		margin-top: 0.875rem;
		padding-top: 0.875rem;
		border-top: 1px solid var(--line);
	}
	.textrow .note {
		color: var(--muted);
		overflow-wrap: anywhere;
	}
	.textrow .note b {
		color: var(--text);
	}
	@media (max-width: 56.24rem) {
		:global(.panel-body:has(> .list)) {
			padding-block: 0;
		}
		.list li,
		.list li:first-child,
		.list li:last-child {
			grid-template-columns: 1rem minmax(0, 1fr);
			align-items: start;
			gap: 0.75rem 0.625rem;
			padding: 1rem 0;
			line-height: 1.4;
		}
		.list li > :nth-child(3) {
			grid-column: 2;
			justify-self: start;
		}
	}
</style>
