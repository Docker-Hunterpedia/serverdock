<script lang="ts">
	// What the bell holds: Needs attention (the entries of Home, without those hidden there) and the change requests that
	// wait. Read when the panel is opened and never otherwise.
	import { onDestroy, onMount } from 'svelte';
	import { runAction } from './api';
	import { isHidden } from './attention.svelte';
	import { domainPath, listDomains, panelStatus } from './domains';
	import { hostFix } from './fixes';
	import { hostStatus } from './hostupdates';
	import { getMaintenance } from './maintenance';
	import Mark from './Mark.svelte';
	import { can, isAdmin } from './me.svelte';
	import { attentionEntries, type Entry } from './overview';
	import { listServers } from './servers';
	import { getShield } from './shield';
	import { getChecks, getDocker, getExposure, listServices, servicePath } from './services';
	import { waiting } from './waiting.svelte';

	const ctrl = new AbortController();
	let entries: Entry[] | undefined = $state();
	let requests: number | undefined = $state();
	let failed = $state(false);
	let partly = $state(false);
	const listed = $derived((entries ?? []).filter((e) => e.key !== 'requests' && !isHidden(e)));

	/** One courtesy read: what cannot be read is said, not taken as nothing. */
	const ask = <T,>(action: string, fn: () => Promise<T>) =>
		can(action)
			? fn().catch(() => {
					partly = true;
					return undefined;
				})
			: Promise.resolve(undefined);

	onMount(async () => {
		const s = ctrl.signal;
		try {
			const [services, exposure, docker, checks, domains, panel, maintenance, shield, servers, changes] = await Promise.all([
				listServices(s),
				ask('system.exposure', () => getExposure(s)),
				ask('system.docker', () => getDocker(s)),
				ask('system.checks', () => getChecks(s)),
				isAdmin() ? ask('domains.list', () => listDomains(undefined, s)) : undefined,
				ask('panel.status', () => panelStatus(s)),
				ask('system.maintenance', () => getMaintenance(s)),
				ask('shield.status', () => getShield(s)),
				ask('servers.list', () => listServers(s)),
				ask('changes.list', () => runAction<{ pending: number }>('changes.list', { brief: true }, s))
			]);
			const fixable = can('host.updates_status') && shield?.checks.some((x) => hostFix(x, undefined));
			const host = fixable ? await hostStatus(s).catch(() => undefined) : undefined;
			if (s.aborted) return;
			requests = changes?.pending;
			entries = attentionEntries({ services, docker, checks, exposed: exposure?.containers.length, domains, panel, maintenance, shield, host, servers: servers?.servers, requests });
			waiting.n = entries.filter((e) => !isHidden(e)).length;
		} catch {
			if (!s.aborted) failed = true;
		}
	});
	onDestroy(() => ctrl.abort());

	/** What an entry offers, as a link: what needs a button is done on Home. */
	function action(e: Entry): { href: string; text: string; external?: boolean } {
		if (e.kind === 'docker') return { href: '/', text: 'Acknowledge on Home' };
		if (e.domain) return { href: domainPath(e.domain.service, e.domain.name), text: 'Open details' };
		if (e.fix?.button) return { href: e.fix.button.href, text: e.fix.button.label };
		if (e.href) return { href: e.href, text: e.hrefText ?? 'Open', external: e.external };
		if (e.service) return { href: servicePath(e.service), text: 'Open the service' };
		return { href: '/', text: 'Open Home' };
	}
</script>

<div class="pop" role="group" aria-label="Notices">
	<h2>Needs attention</h2>
	{#if failed}
		<p class="note"><span aria-hidden="true">◌</span> Could not be read.</p>
	{:else if !entries}
		<p class="note">Loading…</p>
	{:else}
		{#if listed.length}
			<ul role="list">
				{#each listed as e (e.key)}
					{const a = $derived(action(e))}
					<li>
						<Mark symbol={e.symbol} icon={e.icon} />
						<div>
							<span>{#if e.service}<b>{e.service.service}</b>{':'}{' '}{/if}{e.text}</span>
							<a href={a.href} target={a.external ? '_blank' : undefined} rel={a.external ? 'noopener noreferrer' : undefined}>{a.text}<span class="sr">: {e.service?.service ?? e.text}</span></a>
						</div>
					</li>
				{/each}
			</ul>
		{:else if !partly}
			<p class="note">Nothing is waiting.</p>
		{/if}
		{#if partly}<p class="note"><span aria-hidden="true">◌</span> Some details could not be read.</p>{/if}
	{/if}

	{#if can('changes.list')}
		<h2>Change requests</h2>
		<p class="note">
			{#if failed || (entries && requests === undefined)}<span aria-hidden="true">◌</span> Could not be read.
			{:else if !entries}Loading…
			{:else if requests}{requests} {requests === 1 ? 'waits' : 'wait'} for your decision.
			{:else}Nothing is waiting.{/if}
		</p>
		<a class="all" href="/changes">Open Change requests</a>
	{/if}
</div>

<style>
	.pop {
		position: absolute;
		top: calc(100% + 0.25rem);
		right: 0;
		z-index: 12;
		width: min(24rem, 90vw);
		max-height: min(32rem, 80vh);
		overflow-y: auto;
		padding: 0.5rem 0.875rem 0.75rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--panel);
		text-align: left;
		overflow-wrap: anywhere;
	}
	h2 {
		margin: 0.375rem 0 0.25rem;
		font-size: 0.8125rem;
		font-weight: 650;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		grid-template-columns: 1.25rem minmax(0, 1fr);
		gap: 0.5rem;
		padding: 0.375rem 0;
		border-top: 1px solid var(--line);
		font-size: 0.8125rem;
	}
	li a {
		display: inline-flex;
		align-items: center;
		min-height: 2rem;
	}
	li div > span {
		display: block;
	}
	.note {
		margin: 0.25rem 0;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.all {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-size: 0.8125rem;
	}
	@media (max-width: 56.24rem) {
		li {
			padding: 0.75rem 0;
			font-size: 0.875rem;
		}
		li a,
		.all {
			min-height: var(--target);
		}
	}
</style>
