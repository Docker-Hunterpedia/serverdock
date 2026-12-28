<script lang="ts">
	// The servers beside every Infrastructure page: this one and those that report to it. Choosing one opens its page, or its
	// Docker page when that is where you are. Read once when the area is opened; no polling.
	import { onDestroy, onMount } from 'svelte';
	import Icon from './Icon.svelte';
	import Mark from './Mark.svelte';
	import { listServers, serverPath, statusMark, type ServerRow } from './servers';

	/** `inside`: at the end of the sidebar, not a column of its own. */
	let { path, server, inside = false }: { path: string; server: string; inside?: boolean } = $props();
	let rows: ServerRow[] | undefined = $state();
	let failed = $state(false);
	const ctrl = new AbortController();
	onMount(() =>
		listServers(ctrl.signal).then(
			(r) => void (rows = r.servers ?? []),
			() => void (failed = !ctrl.signal.aborted)
		)
	);
	onDestroy(() => ctrl.abort());

	const docker = $derived(path.startsWith('/docker'));
	function to(s: ServerRow) {
		const local = s.kind === 'local';
		// A server that was never connected, or is revoked, has no Docker to ask: its own page says which it is.
		if (docker && s.status !== 'pending' && s.status !== 'revoked') return local ? path : `${path}?server=${encodeURIComponent(s.name)}`;
		return local ? '/infrastructure' : serverPath(s.name);
	}
	const on = (s: ServerRow) => (s.kind === 'local' ? 'local' : s.name) === server;
</script>

<nav class={['servers', { inside }]} aria-label="Servers">
	<div class="top"><p class="eyebrow">Servers</p><a href="/servers" title="Add or manage servers"><Icon name="plus" /><span class="sr">Add or manage servers</span></a></div>
	{#if failed}
		<p class="none"><span aria-hidden="true">◌</span> Could not be read</p>
	{:else}
		<ul role="list">
			{#each rows ?? [] as s (s.name)}
				{const m = $derived(statusMark(s.status))}
				<li>
					<a class="srv" href={to(s)} aria-current={on(s) ? 'true' : undefined}>
						<b>{s.kind === 'local' ? 'This server' : s.name}</b>
						<span class="st"><span class={['mk', { 'icon-ok': m.symbol === '●' }]}><Mark symbol={m.symbol} icon={m.icon} /></span> {m.word} · {s.services} {s.services === 1 ? 'service' : 'services'}</span>
					</a>
				</li>
			{/each}
		</ul>
	{/if}
</nav>

<style>
	.servers {
		padding: 2.25rem 1rem 1rem 1.5rem;
		border-right: 1px solid var(--line);
	}
	.inside {
		margin-top: 1rem;
		padding: 0.75rem 0 0;
		border: 0;
		border-top: 1px solid var(--line);
	}
	.inside .top {
		padding-left: 0.625rem;
	}
	.top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		margin-bottom: 0.5rem;
	}
	.top a {
		display: grid;
		place-items: center;
		width: var(--target);
		height: var(--target);
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
	}
	.top a:hover {
		background: var(--surface-2);
	}
	ul {
		display: grid;
		gap: 0.5rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.srv {
		display: grid;
		gap: 0.125rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		text-decoration: none;
		overflow-wrap: anywhere;
	}
	.srv:hover {
		border-color: var(--field);
	}
	.srv[aria-current] {
		border-color: var(--text);
		background: var(--surface-soft);
	}
	.st,
	.none {
		margin: 0;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	@media (forced-colors: active) {
		.srv[aria-current] {
			border-width: 3px;
		}
	}
</style>
