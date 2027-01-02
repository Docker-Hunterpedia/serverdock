<script lang="ts">
	import { reveal } from '../../../../lib/reveal';
	import Empty from '../../../../lib/Empty.svelte';
	import Icon, { type NavIcon } from '../../../../lib/Icon.svelte';
	// The head of one server's page, its menus and its tabs (plan 0049 S6). What only the server that ServerDock runs on
	// has (services, logs, updates, …) says so on the tabs of another server.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, type Snippet } from 'svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import GuideLink from '../../../../lib/GuideLink.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import { screen } from '../../../../lib/screen.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { runs } from '../../../../lib/host/run.svelte';
	import { ApiError } from '../../../../lib/api';
	import ServerMenus from '../../../../lib/host/ServerMenus.svelte';
	import { forget, readOwn, serverClock, srv, upText } from '../../../../lib/host/current.svelte';
	import { getServer, serverPath, statusMark } from '../../../../lib/servers';
	import { loadErrorMessage } from '../../../../lib/services';
	import { docUrl } from '../../../../lib/site';

	let { children }: { children: Snippet } = $props();
	const name = $derived(page.params.name ?? 'local');
	const local = $derived(name === 'local');
	const label = $derived(local ? 'This server' : name);
	const base = $derived(serverPath(name));
	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const sub = $derived(path.slice(base.length));
	const TABS = [
		['', 'Overview'],
		['/services', 'Services'],
		['/logs', 'Logs'],
		['/firewall', 'Firewall'],
		['/updates', 'Updates'],
		['/disk', 'Disk'],
		['/terminal', 'Terminal'],
		['/settings', 'Settings']
	];
	const ICONS: Record<string, NavIcon> = { '': 'info', '/services': 'services', '/logs': 'list', '/firewall': 'shield', '/updates': 'up', '/disk': 'disk', '/terminal': 'terminal', '/settings': 'settings' };
	const tabTitle = $derived(TABS.find((t) => t[0] === sub)?.[1] ?? '');
	const s = $derived(srv.name === name ? srv.s : undefined);
	const mark = $derived(s ? statusMark(s.status, !!s.token_expires_at && new Date(s.token_expires_at).getTime() <= Date.now()) : undefined);
	let now = $state(Date.now());
	const timer = setInterval(() => !document.hidden && (now = Date.now()), 15_000);
	let missing = $state(false);
	let loadError = $state('');
	let ctrl: AbortController | undefined;
	onDestroy(() => {
		clearInterval(timer);
		ctrl?.abort();
		forget('');
	});

	async function loadRow(n: string, signal: AbortSignal) {
		try {
			const d = await getServer(n, signal);
			if (!signal.aborted) srv.s = d;
		} catch (e) {
			if (signal.aborted) return;
			if (e instanceof ApiError && e.status === 404) missing = true;
			else loadError = (await loadErrorMessage(e)) ?? '';
		}
	}
	$effect.pre(() => {
		const n = name;
		if (srv.name === n) return;
		forget(n);
		missing = false;
		loadError = '';
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		// The overview reads the row itself, with its own words for what it finds.
		if (page.url.pathname.replace(/\/+$/, '') !== serverPath(n)) void loadRow(n, c.signal);
		if (n === 'local') void readOwn(c.signal);
	});

	const facts = $derived(
		local
			? [srv.host?.hostname, srv.host?.os_name, s?.hub_version && `ServerDock ${s.hub_version}`, upText(srv.host?.uptime_seconds), serverClock(now)].filter((x): x is string => !!x)
			: [s?.agent_version && `ServerDock ${s.agent_version}`, s?.docker_version && `Docker ${s.docker_version}`].filter((x): x is string => !!x)
	);

	/** A change is told on the pages of the server it was about. */
	// Filled a moment after the region is on the page: a region that arrives already filled is not read out.
	let listening = $state(false);
	onMount(() => {
		const t = setTimeout(() => (listening = true), 150);
		return () => clearTimeout(t);
	});
	const ended = $derived(listening && runs.ended?.server === name ? runs.ended : undefined);
	/** The button goes with the message: the heading takes the focus. */
	function dismiss() {
		runs.ended = undefined;
		document.querySelector<HTMLElement>('main h1')?.focus();
	}

	let strip: HTMLElement | undefined = $state();
	// On a narrow screen the strip of tabs scrolls: the open tab is brought into view.
	$effect(() => {
		void path;
		void tick().then(() => {
			const a = strip?.querySelector<HTMLElement>('[aria-current]');
			if (a && strip) strip.scrollLeft = a.offsetLeft - (strip.clientWidth - a.offsetWidth) / 2;
		});
	});
</script>

<svelte:head>{#if missing}<title>Server not found · ServerDock</title>{:else if sub !== '' && !local}<title>{label} · Servers · ServerDock</title>{/if}</svelte:head>

{#if missing}
	<Empty>
		<PageHeading>Server not found</PageHeading>
		<p>There is no server called <code>{name}</code>. It may have been removed.</p>
		<p><a class="button" href="/servers">Back to Servers</a></p>
	</Empty>
{:else}
	{#if !srv.gone}
		<div class="head server-head">
			<div>
				<p class="eyebrow"><a href="/infrastructure">Infrastructure</a> / <a href="/servers">Servers</a></p>
				<PageHeading>{label}<span class="sr">, {tabTitle}</span> {#if mark}<Badge symbol={mark.symbol} icon={mark.icon} word={mark.word} tone={s?.status === 'instance_changed' ? 'strong' : s?.status === 'revoked' || s?.status === 'pending' ? 'dashed' : 'normal'} />{/if}</PageHeading>
				{#if facts.length}<ul class="facts" role="list" data-testid="server-facts" title={facts.join(' · ')}>{#each facts as f, i (i)}<li>{f}</li>{/each}</ul>{/if}
			</div>
			<div class="actions">
				{#if local}<ServerMenus />{/if}
				<GuideLink href={sub === '/firewall' ? docUrl('guides/firewall/') : docUrl('guides/your-server/')} about="this page" />
			</div>
		</div>
		<nav aria-label="{label} pages" class="tabstrip" {@attach reveal} bind:this={strip}>
			<ul role="list">
				{#each TABS as [at, title] (at)}<li><a href="{base}{at}" aria-current={sub === at ? 'page' : undefined}><Icon name={ICONS[at]} />{title}</a></li>{/each}
			</ul>
		</nav>
	{/if}
	<!-- How a change ended whose dialog was closed. The status is always there, so that it is heard. -->
	<div class={['run-end', { shown: !!ended }]}>
		<div role="status" data-testid="run-ended">
			{#if ended}<p><StatusIcon name={ended.ok ? 'ok' : ended.unknown ? 'info' : 'error'} /> <span>{ended.text}</span></p>{/if}
		</div>
		{#if ended}<button type="button" onclick={dismiss}>Dismiss<span class="sr"> the message about the last change</span></button>{/if}
	</div>
	{#if sub !== '' && loadError}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read this server's row. {loadError}</p>{/if}
	{#if sub === '' || local}
		{@render children()}
	{:else}
		<Card id="only-here" title="On this server only" testid="only-here" landmark={false}>
			<p class="note">This page works for the server ServerDock runs on. {name} has its status, its address and its apps under Overview, and what Docker holds there on the Docker page.</p>
			<p><a class="button" href={base}>Overview of {name}</a> <a class="button" href="/servers/local{sub}">The same page of this server</a></p>
		</Card>
	{/if}
{/if}

<style>
	.server-head {
		align-items: flex-start;
	}
	.server-head .actions {
		flex-wrap: wrap;
		align-items: center;
	}
	.facts {
		display: flex;
		flex-wrap: wrap;
		margin: 0.25rem 0 0;
		padding: 0;
		list-style: none;
		color: var(--faint);
	}
	.facts li {
		overflow-wrap: anywhere;
	}
	.facts li:not(:last-child)::after {
		content: '·';
		content: '·' / '';
		padding: 0 0.5rem;
	}
	/* A phone: the Guide stands beside the title, the server's two menus share the row under it. */
	@media (max-width: 56.24rem) {
		.server-head .actions :global(.menu-button-root) {
			flex: 1 1 8rem;
			order: 3;
		}
		/* The facts on one line, cut where the page ends; all of them are in the title and read out. */
		.server-head .facts {
			display: block;
			flex: 0 0 100%;
			overflow: hidden;
			white-space: nowrap;
			text-overflow: ellipsis;
		}
		.server-head .facts li {
			display: inline;
		}
		.server-head .actions :global(.trigger) {
			gap: 0.375rem;
			padding-inline: 0.5rem;
			white-space: normal; /* a label wraps when it alone is wider than the page */
		}
	}
	.tabstrip {
		position: relative;
	}
	.run-end.shown {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		margin: 0 0 1.125rem;
		padding: 0.625rem 1rem;
		border: 1px solid var(--field);
		border-radius: 0.75rem;
		overflow-wrap: anywhere;
	}
	.run-end p {
		display: flex;
		gap: 0.5rem;
		margin: 0;
	}
	/* Touch: the links above the heading are targets of the project's size. */
	@media (pointer: coarse), (max-width: 56.24rem) {
		.server-head .eyebrow a {
			display: inline-flex;
			align-items: center;
			justify-content: center;
			min-width: var(--target);
			min-height: var(--target);
		}
	}
</style>
