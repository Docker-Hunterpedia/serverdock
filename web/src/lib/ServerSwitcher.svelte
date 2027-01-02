<script lang="ts" module>
	/** The pages that differ per server: only there is there anything to switch. */
	export const perServer = (path: string) => /^\/(docker|infrastructure|shield\/bans|settings\/housekeeping|servers\/[^/]+)(\/|$)/.test(path);
</script>

<script lang="ts">
	// The one way to choose the server a page shows: a button in the header (on phones under the page's title) that opens
	// the list of servers. With one server there is nothing to choose, and it is not shown. Read once; no polling.
	import { onDestroy, onMount, tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import Icon from './Icon.svelte';
	import { listServers, serverPath, statusMark, type ServerRow } from './servers';
	import StatusIcon from './StatusIcon.svelte';

	let rows: ServerRow[] = $state([]);
	const ctrl = new AbortController();
	onMount(() => {
		// A list that cannot be read offers no choice; the page says what it shows.
		listServers(ctrl.signal).then((r) => void (rows = r.servers ?? []), () => {});
	});
	onDestroy(() => ctrl.abort());

	const path = $derived(page.url.pathname);
	const part = $derived(/^\/servers\/([^/]+)/.exec(path)?.[1]);
	const current = $derived(part ? decodeURIComponent(part) : (page.url.searchParams.get('server') || 'local'));
	const id = (s: ServerRow) => (s.kind === 'local' ? 'local' : s.name);
	const nameOf = (s: ServerRow) => (s.kind === 'local' ? 'This server' : s.name);
	// A server that was never connected, or is revoked, has nothing to show on these two pages.
	const usable = $derived(/^\/(shield|settings)\//.test(path) ? rows.filter((s) => id(s) === current || (s.status !== 'pending' && s.status !== 'revoked')) : rows);
	const shown = $derived(usable.find((s) => id(s) === current));

	// Connected or not: what needs attention is the bell's to say.
	const fine = (s: ServerRow) => !['offline', 'pending', 'revoked', 'upgrading'].includes(s.status);
	const word = (s: ServerRow) => (fine(s) ? 'Connected' : s.status === 'offline' ? 'Not connected' : statusMark(s.status).word);
	function line(s: ServerRow) {
		if (s.status === 'offline') return s.last_seen_at ? `Not connected, last seen ${seen(s.last_seen_at)}` : 'Not connected, not seen yet';
		return `${word(s)} · ${s.services} ${s.services === 1 ? 'service' : 'services'}`;
	}
	const seen = (iso: string) => `${new Date(iso).toLocaleString('en-GB', { timeZone: 'UTC', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })} UTC`;

	/** The same page and tab, for another server. */
	function to(s: ServerRow) {
		const local = s.kind === 'local';
		const query = local ? '' : `?server=${encodeURIComponent(s.name)}`;
		if (part) return path.replace(`/servers/${part}`, `/servers/${encodeURIComponent(id(s))}`);
		if (/^\/(shield|settings)\//.test(path)) return path + query;
		if (path.startsWith('/docker') && s.status !== 'pending' && s.status !== 'revoked') return path + query;
		return local ? '/infrastructure' : serverPath(s.name);
	}

	let open = $state(false);
	let find = $state('');
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	const many = $derived(usable.length > 8);
	const listed = $derived(usable.filter((s) => nameOf(s).toLowerCase().includes(find.trim().toLowerCase())));
	const stops = () => [...(root?.querySelectorAll<HTMLElement>('.pop input, .pop button, .pop a') ?? [])];

	async function toggle() {
		open = !open;
		find = '';
		if (!open) return;
		await tick();
		(root?.querySelector<HTMLElement>('.pop input') ?? root?.querySelector<HTMLElement>('.pop [aria-current]') ?? stops()[0])?.focus();
	}
	function close() {
		open = false;
		button?.focus();
	}
	function pick(s: ServerRow) {
		close();
		if (id(s) !== current) void goto(to(s), { reset: false });
	}
	function keydown(e: KeyboardEvent) {
		if (!open) return;
		if (e.key === 'Escape') {
			e.preventDefault();
			close();
			return;
		}
		if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(e.key)) return;
		// In the filter field, Home and End move the caret.
		if (e.target instanceof HTMLInputElement && (e.key === 'Home' || e.key === 'End')) return;
		e.preventDefault();
		const all = stops();
		const at = all.indexOf(document.activeElement as HTMLElement);
		const next = e.key === 'Home' ? 0 : e.key === 'End' ? all.length - 1 : (at + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length;
		all[next]?.focus();
	}
	const outside = (e: PointerEvent) => {
		if (open && !(root && e.composedPath().includes(root))) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

{#if usable.length > 1}
	<!-- svelte-ignore a11y_no_static_element_interactions (Escape, arrows and focus leaving, of the controls inside) -->
	<div class="switch" bind:this={root} onkeydown={keydown} onfocusout={left}>
		<button type="button" class="face" bind:this={button} aria-expanded={open} aria-label="Server shown: {shown ? `${nameOf(shown)}, ${word(shown).toLowerCase()}` : current}" onclick={toggle}>
			<Icon name="servers" />
			<b>{shown ? nameOf(shown) : current}</b>
			{#if shown}{#if fine(shown)}<span class="dot ok" aria-hidden="true"></span>{:else}<StatusIcon name="warn" />{/if}{/if}
			<span class="updown" aria-hidden="true"><Icon name="chevron" /><Icon name="chevron" /></span>
		</button>
		{#if open}
			<div class="pop" role="group" aria-label="Show pages for">
				<p class="eyebrow" aria-hidden="true">Show pages for</p>
				{#if many}<input type="search" aria-label="Filter servers" placeholder="Filter servers" bind:value={find} />{/if}
				<ul role="list" class={{ long: many }}>
					{#each listed as s (s.name)}
						<li>
							<button type="button" class="row" aria-current={id(s) === current ? 'true' : undefined} onclick={() => pick(s)}>
								{#if fine(s)}<span class="dot ok" aria-hidden="true"></span>{:else}<StatusIcon name="warn" />{/if}
								<span class="who"><b>{nameOf(s)}</b><small>{line(s)}</small></span>
								{#if id(s) === current}<span class="tick" aria-hidden="true">✓</span>{/if}
							</button>
						</li>
					{:else}
						<li class="none">No server has this name.</li>
					{/each}
				</ul>
				<div class="more">
					<a class="row" href="/servers?add=1" onclick={() => (open = false)}><Icon name="plus" />Add server</a>
					<a class="row" href="/servers" onclick={() => (open = false)}><Icon name="list" />All servers</a>
				</div>
			</div>
		{/if}
	</div>
{/if}

<style>
	.switch {
		position: relative;
		min-width: 0;
	}
	.face {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		max-width: 16rem;
		padding: 0 0.625rem;
		background: var(--surface);
	}
	b {
		overflow: hidden;
		font-weight: 600;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.face :global(.icon) {
		flex: none;
	}
	.updown {
		display: grid;
		margin-left: auto;
		color: var(--muted);
	}
	.updown :global(.icon) {
		width: 0.75rem;
		height: 0.75rem;
		margin-block: -0.125rem;
	}
	.updown :global(.icon:first-child) {
		transform: rotate(180deg);
	}
	.pop {
		position: absolute;
		top: calc(100% + 0.25rem);
		left: 0;
		z-index: 12;
		width: 18rem;
		padding: 0.25rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--panel);
		text-align: left;
	}
	.eyebrow {
		margin: 0.375rem 0.625rem;
	}
	input {
		width: 100%;
		min-height: var(--target);
		margin-bottom: 0.25rem;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.long {
		max-height: min(22rem, 55vh);
		overflow-y: auto;
	}
	li {
		margin: 0;
	}
	.row {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		width: 100%;
		min-height: var(--target);
		padding: 0.3125rem 0.625rem;
		border: 0;
		border-radius: 0.375rem;
		background: none;
		color: var(--text);
		font-weight: 500;
		text-align: left;
		text-decoration: none;
	}
	.row:hover {
		background: var(--surface-2);
	}
	.who {
		display: grid;
		flex: 1;
		min-width: 0;
	}
	small {
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.row :global(.icon) {
		flex: none;
		width: 1rem;
		height: 1rem;
	}
	.none {
		padding: 0.5rem 0.625rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.more {
		margin-top: 0.25rem;
		padding-top: 0.25rem;
		border-top: 1px solid var(--line);
	}
	@media (max-width: 56.24rem) {
		.switch,
		.face,
		.pop {
			width: 100%;
			max-width: none;
		}
		.switch {
			margin-block: 0.5rem 0.75rem;
		}
		.row {
			min-height: 3rem;
		}
	}
</style>
