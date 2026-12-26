<script lang="ts">
	// Search or jump to: every project, app, page and setting in one list. The apps are read when it opens; typing asks the
	// server nothing. A combobox with a listbox: the focus stays in the field, the arrow keys move through the list.
	import { goto } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
	import Icon, { type NavIcon } from './Icon.svelte';
	import { closeOnLeave } from './leave';
	import { isAdmin } from './me.svelte';
	import { areas, projectPath } from './nav';
	import { listServices, servicePath, type Service } from './services';

	type Hit = { group: string; label: string; note: string; href: string; icon: NavIcon };
	let dialog: HTMLDialogElement | undefined = $state();
	let field: HTMLInputElement | undefined = $state();
	let list: HTMLElement | undefined = $state();
	let query = $state('');
	let at = $state(0);
	let services: Service[] | undefined = $state();
	let failed = $state(false);
	let ctrl: AbortController | undefined;

	export function show() {
		if (!dialog || dialog.open) return;
		query = '';
		at = 0;
		dialog.showModal();
		field?.focus();
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		failed = false;
		listServices(c.signal).then(
			(s) => (services = s),
			() => (failed = !c.signal.aborted)
		);
	}
	const close = () => dialog?.close();
	closeOnLeave(close);
	onDestroy(() => ctrl?.abort());

	const all = $derived.by(() => {
		const out: Hit[] = [];
		const projects = new Map<string, number>();
		for (const s of services ?? []) projects.set(s.project, (projects.get(s.project) ?? 0) + 1);
		for (const [p, n] of projects) out.push({ group: 'Projects', label: p, note: `${n} ${n === 1 ? 'service' : 'services'}`, href: projectPath(p), icon: 'overview' });
		for (const s of services ?? []) out.push({ group: 'Services', label: s.service, note: s.domains?.[0]?.name ?? '', href: servicePath(s), icon: s.database ? 'databases' : 'services' });
		if (isAdmin()) {
			out.push({ group: 'Create', label: 'New service', note: 'An image, a Git repository or a folder', href: '/services/new', icon: 'plus' });
			out.push({ group: 'Create', label: 'New database', note: 'Postgres, MySQL, Redis and more', href: '/databases/new', icon: 'plus' });
			out.push({ group: 'Create', label: 'From a Compose file', note: '', href: '/compose', icon: 'plus' });
		}
		for (const a of areas()) for (const it of a.items) out.push({ group: a.title === 'Settings' ? 'Settings' : 'Pages', label: it.label, note: it.words ?? '', href: it.href, icon: it.icon });
		return out;
	});
	const hits = $derived.by(() => {
		const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
		const found = all.filter((h) => words.every((w) => `${h.label} ${h.note} ${h.group}`.toLowerCase().includes(w)));
		// Not more than a screen can show: 6 of each kind until something is typed.
		const n = new Map<string, number>();
		return found.filter((h) => (n.set(h.group, (n.get(h.group) ?? 0) + 1), n.get(h.group)! <= (words.length ? 12 : 6)));
	});
	const said = $derived(hits.length === 0 ? 'Nothing found.' : `${hits.length} ${hits.length === 1 ? 'result' : 'results'}`);

	async function move(to: number) {
		at = hits.length ? (to + hits.length) % hits.length : 0;
		await tick();
		list?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest', behavior: 'instant' });
	}
	function open(h: Hit | undefined) {
		if (!h) return;
		close();
		void goto(h.href);
	}
	function keydown(e: KeyboardEvent) {
		if (e.isComposing) return;
		if (e.key === 'ArrowDown') void move(at + 1);
		else if (e.key === 'ArrowUp') void move(at - 1);
		else if (e.key === 'Enter') open(hits[at]);
		else return;
		e.preventDefault();
	}
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions (a press on the backdrop closes it; Escape does the same) -->
<dialog bind:this={dialog} aria-label="Search or jump to" onclick={(e) => e.target === dialog && close()}>
	<div class="top">
		<Icon name="search" />
		<input bind:this={field} type="text" role="combobox" aria-label="Search or jump to" aria-expanded="true" aria-controls="qs-list" aria-activedescendant={hits.length ? `qs-${at}` : undefined} aria-autocomplete="list" placeholder="Search projects, services, settings…" autocomplete="off" spellcheck="false" bind:value={query} oninput={() => (at = 0)} onkeydown={keydown} />
		<button type="button" onclick={close}>Close</button>
	</div>
	<p class="sr" role="status">{query ? said : ''}</p>
	{#if failed}<p class="none">The services could not be read. Pages and settings are still here.</p>{/if}
	<div class="list" id="qs-list" role="listbox" aria-label="Results" bind:this={list}>
		{#each hits as h, i (h.group + h.href)}
			{#if h.group !== hits[i - 1]?.group}<div class="grp" role="presentation">{h.group}</div>{/if}
			<!-- svelte-ignore a11y_click_events_have_key_events (the field has the keys) -->
			<div class="hit" role="option" tabindex="-1" id="qs-{i}" aria-selected={i === at} onclick={() => open(h)} onpointermove={() => (at = i)}>
				<Icon name={h.icon} /><span class="l">{h.label}</span><span class="n">{h.note}</span>
			</div>
		{/each}
	</div>
	{#if hits.length === 0}<p class="none">Nothing found for “{query}”.</p>{/if}
</dialog>

<style>
	dialog {
		width: min(40rem, calc(100vw - 1.5rem));
		max-height: min(34rem, calc(100dvh - 3rem));
		margin: min(12vh, 6rem) auto auto;
		padding: 0;
		overflow: hidden;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.75rem;
	}
	dialog[open] {
		display: flex;
		flex-direction: column;
	}
	.top {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		padding: 0.5rem 0.5rem 0.5rem 1rem;
		border-bottom: 1px solid var(--line);
	}
	input {
		flex: 1;
		min-width: 0;
		min-height: var(--target);
		padding: 0;
		border: 0;
		font: inherit;
		font-size: 1rem;
		color: var(--text);
		background: none;
	}
	input:focus-visible {
		outline: none;
	}
	.top:has(input:focus-visible) {
		box-shadow: inset 0 -2px 0 var(--focus);
	}
	.list {
		overflow-y: auto;
		padding: 0 0.5rem 0.5rem;
	}
	.grp {
		padding: 0.875rem 0.625rem 0.375rem;
		color: var(--faint);
		font-size: 0.6875rem;
		font-weight: 600;
		letter-spacing: 0.08em;
		text-transform: uppercase;
	}
	.hit {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		min-height: var(--target);
		padding: 0.25rem 0.625rem;
		border: 1px solid transparent;
		border-radius: 0.375rem;
		cursor: pointer;
	}
	.hit[aria-selected='true'] {
		background: var(--surface-2);
		border-color: var(--line-2);
	}
	.l {
		font-weight: 550;
		overflow-wrap: anywhere;
	}
	.n {
		margin-left: auto;
		min-width: 0;
		overflow: hidden;
		color: var(--muted);
		font-size: 0.8125rem;
		text-align: right;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.none {
		margin: 0;
		padding: 1rem;
		color: var(--muted);
	}
	@media (forced-colors: active) {
		.hit[aria-selected='true'] {
			border: 2px solid Highlight;
		}
		.top:has(input:focus-visible) {
			outline: 2px solid Highlight;
			outline-offset: -2px;
		}
	}
</style>
