<script lang="ts">
	import Line from '../../../lib/Line.svelte';
	import Card from '../../../lib/Card.svelte';
	import Icon from '../../../lib/Icon.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	// Servers (plans 0028 D7 and 0031 D12): this server and the servers that report to it, each with its status in words and
	// icon. "Add server" issues a one-time enrollment token. A server's own page has Check now, Re-enroll and Revoke.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Badge from '../../../lib/Badge.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import ServerEnroll from '../../../lib/ServerEnroll.svelte';
	import { CERT_WARN_DAYS, GUIDE_URL, certDaysLeft, expiresText, listServers, serverPath, statusMark, type ServerRow } from '../../../lib/servers';
	import { loadErrorMessage } from '../../../lib/services';
	import { absolute } from '../../../lib/time';

	let servers: ServerRow[] | undefined = $state();
	let enabled = $state(true);
	let loadError: string | null = $state(null);
	let status = $state('Loading the servers…');
	let ctrl: AbortController | undefined;
	let enroll: ServerEnroll | undefined = $state();
	let alerts: Alerts | undefined = $state();

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await listServers(c.signal);
			if (c !== ctrl) return;
			servers = out.servers ?? [];
			enabled = out.enabled;
			loadError = null;
			status = announce ? `Updated. ${servers.length} ${servers.length === 1 ? 'server' : 'servers'}.` : '';
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				loadError = msg;
				status = '';
			}
		}
	}
	onMount(async () => {
		await load();
		// "Add server" of the server switcher leads here.
		if (enabled && page.url.searchParams.get('add') === '1') enroll?.open();
	});
	onDestroy(() => ctrl?.abort());

	const remote = $derived((servers ?? []).filter((s) => s.kind !== 'local'));
	const expired = (s: ServerRow) => !!s.token_expires_at && new Date(s.token_expires_at).getTime() <= Date.now();

	/** A disabled action (remote servers are off): say why instead of doing nothing. */
	async function off() {
		status = '';
		await tick();
		status = 'Remote servers are turned off on this server: start it with --agent-listen first.';
	}
</script>

<svelte:head>
	<title>Servers · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Servers</PageHeading>
		<p class="sub">Where your apps run · <a href="/moves">Moves of apps</a></p>
	</div>
	<div class="actions">
		<RefreshButton onclick={() => load(true)} />
		<button type="button" class="primary" onclick={() => (enabled ? enroll?.open() : off())} aria-disabled={enabled ? undefined : 'true'} aria-describedby={enabled ? undefined : 'off-why'}><Icon name="plus" />Add server…</button>
	</div>
</div>

<Alerts error={loadError ? `Status unknown: could not load the servers. ${loadError}` : null} {status} bind:this={alerts} />

{#if loadError}
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if servers === undefined}
	<p class="note">Loading the servers…</p>
{:else}
	{#if !enabled}
		<section class="panel" aria-labelledby="off-title" data-testid="servers-off">
			<h2 id="off-title">Remote servers are turned off</h2>
			<p id="off-why">This server does not accept other servers yet. Start ServerDock with <code>--agent-listen :7443</code> and <code>--agent-san</code> set to the name other servers use to reach it, then open port 7443 to them.</p>
			<p><a class="docs" href={GUIDE_URL} target="_blank" rel="noopener noreferrer">How to add a server (opens the website)</a></p>
		</section>
	{/if}
	<Card id="server-list" title="All servers" testid="servers">
		<ResponsiveTable
			caption="Servers"
			hideCaption
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'status', label: 'Status', phone: 'state' },
				{ key: 'projects', label: 'Projects', phone: 'row' },
				{ key: 'services', label: 'Services', phone: 'row' },
				{ key: 'agent', label: 'Agent', phone: 'row' },
				{ key: 'cert', label: 'Certificate', phone: 'row' },
				{ key: 'seen', label: 'Last seen', phone: 'row' }
			]}
			rows={servers}
			rowKey={(s) => s.name}
			rowLabel={(s) => (s.kind === 'local' ? 'This server' : s.name)}
			empty="No servers."
		>
			{#snippet phone(s)}
				{const local = $derived(s.kind === 'local')}
				{const days = $derived(!local && s.cert_not_after ? (certDaysLeft(s) ?? 0) : undefined)}
				<Line
					facts={[
						`${s.projects} ${s.projects === 1 ? 'project' : 'projects'}`,
						`${s.services} ${s.services === 1 ? 'service' : 'services'}`,
						local ? `ServerDock ${s.hub_version ?? ''}` : s.agent_version ? `agent ${s.agent_version}` : 'agent unknown',
						!local && (s.cert_not_after ? `certificate until ${absolute(s.cert_not_after)}` : 'no certificate'),
						!local && (s.last_seen_at ? `last seen ${absolute(s.last_seen_at)}` : 'never seen')
					]}
				>
					{#snippet name()}{#if local}<a href={serverPath('local')} data-server="local">This server</a>{:else}<a href={serverPath(s.name)}><code data-server={s.name}>{s.name}</code></a>{/if}{/snippet}
					{#snippet badge()}
						{const m = $derived(statusMark(s.status, expired(s)))}
						<Badge symbol={m.symbol} icon={m.icon} word={m.word} tone={s.status === 'instance_changed' ? 'strong' : s.status === 'revoked' || s.status === 'pending' ? 'dashed' : 'normal'} />
					{/snippet}
					{#snippet note()}
						{#if s.status === 'pending' && s.token_expires_at}Token works until {absolute(s.token_expires_at)}.{' '}{/if}{#if s.attention}{s.attention}{' '}{/if}{#if s.status === 'too_old'}Upgrade its agent.{' '}{/if}{#if days !== undefined && days <= CERT_WARN_DAYS}{expiresText(days)}{days < 0 ? ': re-enroll it' : ''}{/if}
					{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(s, key)}
				{#if key === 'name'}
					{#if s.kind === 'local'}<a href={serverPath('local')} data-server="local">This server</a>{:else}<a href={serverPath(s.name)}><code data-server={s.name}>{s.name}</code></a>{/if}
				{:else if key === 'status'}
					{const m = $derived(statusMark(s.status, expired(s)))}
					<Badge symbol={m.symbol} icon={m.icon} word={m.word} tone={s.status === 'instance_changed' ? 'strong' : s.status === 'revoked' || s.status === 'pending' ? 'dashed' : 'normal'} />
					{#if s.status === 'pending' && s.token_expires_at}<span class="sub2">Token works until {absolute(s.token_expires_at)}</span>{/if}
					{#if s.attention}<span class="sub2">{s.attention}</span>{/if}
				{:else if key === 'projects'}{s.projects}
				{:else if key === 'services'}{s.services}
				{:else if key === 'agent'}
					{#if s.kind === 'local'}ServerDock {s.hub_version ?? ''}
					{:else if s.agent_version}{s.agent_version}{#if s.status === 'too_old'}{' '}<strong>upgrade</strong>{/if}
					{:else}Unknown{/if}
				{:else if key === 'cert'}
					{#if s.kind === 'local'}Not applicable
					{:else if s.cert_not_after}
						{absolute(s.cert_not_after)}
						{const days = $derived(certDaysLeft(s) ?? 0)}
						{#if days <= CERT_WARN_DAYS}<strong class="sub2">{expiresText(days)}{days < 0 ? ': re-enroll it' : ''}</strong>{/if}
					{:else}None{/if}
				{:else if s.kind === 'local'}Now
				{:else if s.last_seen_at}{absolute(s.last_seen_at)}
				{:else}Never{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>
	{#if remote.length === 0}
		<section class="panel" aria-labelledby="empty-title" data-testid="servers-empty">
			<h2 id="empty-title">Only this server so far</h2>
			<ol class="steps">
				<li>Choose <strong>Add server…</strong> and give the new server a name.</li>
				<li>Run the command it shows on the new server (it needs the <code>serverdock</code> binary).</li>
				<li>Start <code>serverdock agent</code> there. It shows up here as Connected.</li>
			</ol>
			<p><a class="docs" href={GUIDE_URL} target="_blank" rel="noopener noreferrer">Read the guide (opens the website)</a></p>
		</section>
	{/if}
{/if}

<ServerEnroll bind:this={enroll} onadded={() => load()} />

<style>
	.panel {
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		padding: 1rem 1.125rem;
		background: var(--surface-soft);
		margin: 1rem 0;
	}
	.panel h2 {
		margin-top: 0;
	}
	.steps {
		margin: 0 0 0.75rem;
		padding-left: 1.25rem;
	}
	.steps li {
		margin: 0 0 0.375rem;
	}
	.docs {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.sub2 {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
</style>
