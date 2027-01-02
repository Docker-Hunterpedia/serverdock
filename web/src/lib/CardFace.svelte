<script lang="ts">
	// What a service's card says, on the canvas and in the grid. The name's link covers the whole card; "⋯" stays above it.
	import Icon from './Icon.svelte';
	import Mark from './Mark.svelte';
	import StateBadge from './StateBadge.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { engineOf } from './gridfilter';
	import { menuAsked, openMenu, popmenu } from './menupop.svelte';
	import { previewNumber } from './previews';
	import { getProject } from './project.svelte';
	import type { Link } from './projectgraph';
	import type { MenuEntry } from './MenuButton.svelte';
	import { websiteOf } from './servicemenu';
	import { appAddress, deployStatusInfo, servicePath, type Service } from './services';
	import { absolute, relative } from './time';
	import { builtHere } from './versions';

	type Props = {
		s: Service;
		/** What it uses, read from its variables. */
		uses: Link[];
		/** When the state was read. */
		now: number;
		menu: (s: Service) => MenuEntry[];
		/** Keys of the canvas, on the card's link. */
		onkeydown?: (e: KeyboardEvent) => void;
		/** The canvas cancels the click that ends a drag. */
		onclick?: (e: MouseEvent) => void;
		/** On the canvas the lines are only drawn: they are said to a screen reader instead. */
		quiet?: boolean;
		/** The grid on a phone: three rows, and no "as of" (the page says when it was read, once). */
		compact?: boolean;
	};
	let { s, uses, now, menu, onkeydown, onclick, quiet = false, compact = false }: Props = $props();
	const l = $derived(s.last_deploy);
	const kind = $derived(s.database ? engineOf(s.image_ref) : s.static ? 'Static site' : s.git ? 'Built from Git' : builtHere(s.image_ref) ? 'Uploaded folder' : s.image_ref);
	const address = $derived.by(() => {
		const d = s.domains?.find((x) => x.primary) ?? s.domains?.[0];
		return d ? d.unicode || d.name : s.public_port ? appAddress(s.public_port) : '';
	});
	const project = getProject();
	/** A preview is made to be looked at, so its address is a link of its own, above the card's. */
	const site = $derived(previewNumber(project.ref?.environment) ? websiteOf(s) : '');
	// A delete that stopped halfway must not look like a normal service.
	const problem = $derived(
		s.needs_attention === 'delete_interrupted' ? 'A delete was interrupted' : s.needs_attention === 'delete_confirm_again' ? 'Delete asks to be confirmed again' : s.restore_held ? 'Held after a restore' : s.oom ? 'Ran out of memory' : ''
	);
	const uid = $props.id();
	let dots: HTMLButtonElement | undefined = $state();

	const show = (at: HTMLElement | { x: number; y: number }, from: HTMLElement | null) => openMenu(`Actions for ${s.name}`, menu(s), at, from);
	function keys(e: KeyboardEvent) {
		const link = e.currentTarget as HTMLElement;
		if (menuAsked(e)) return show(link.closest<HTMLElement>('[data-service]') ?? link, link);
		onkeydown?.(e);
	}
</script>

<div class={['face', { compact }]}>
	<span class="sq" aria-hidden="true"><Icon name={s.database ? 'databases' : s.static ? 'globe' : 'services'} /></span>
	<div class="nm">
		<h3 title={compact ? s.name : undefined}><a href={servicePath(s)} draggable="false" data-open aria-describedby={uses.length && quiet ? `${uid}-uses` : undefined} onkeydown={keys} {onclick}>{s.name}</a></h3>
		<span class="kind" title={compact ? kind : undefined}>{kind}</span>
	</div>
	{#if compact}<StateBadge state={s.state} instances={s.instances} />{/if}
	<button type="button" class="dots" bind:this={dots} aria-haspopup="menu" aria-expanded={popmenu.open && popmenu.from === dots} onclick={(e) => show(e.currentTarget, e.currentTarget)}><Icon name="more" /><span class="sr">Actions for {s.name}</span></button>
</div>
{#snippet where()}
	<p class={['addr', { none: !address }]}>{#if site}<a class="open" href={site} target="_blank" rel="noopener noreferrer" draggable="false"><Icon name="external" /><span>{address}</span><span class="sr"> (opens the preview in a new tab)</span></a>{:else if address}<Icon name="globe" /><span>{address}</span>{:else}<span>{s.database ? 'Reached by the project’s services' : 'Not exposed'}</span>{/if}</p>
{/snippet}
{#snippet facts()}
	{#if uses.length}
		{#if quiet}<span class="sr" id="{uid}-uses">Uses {uses.map((u) => u.to).join(' and ')}</span>
		{:else}<p class="uses">Uses {#each uses as u, i (u.to)}{i ? ', ' : ''}<b title={u.names.join(', ')}>{u.to}</b>{/each}</p>{/if}
	{/if}
	{#if s.lock}<p class="lockmark"><Icon name="lock" /> Locked</p>{/if}
{/snippet}
{#if compact}
	<div class="line">{@render where()}{@render facts()}</div>
{:else}
	{@render where()}
	<div class="st"><StateBadge state={s.state} instances={s.instances} /> <span class="asof">as of <time datetime={new Date(now).toISOString()}>{absolute(new Date(now)).slice(11)}</time></span></div>
	{@render facts()}
{/if}
{#if problem}<p class="why"><StatusIcon name="warn" /> {problem}</p>{/if}
<p class="last">
	{#if l}
		{const m = $derived(deployStatusInfo(l.status))}
		{const at = $derived(l.finished_at ?? l.created_at)}
		<span>Deploy #{l.number}</span>
		<span class={{ wrong: l.status === 'failed' }}><Mark symbol={m.symbol} icon={m.icon} /> {l.status === 'running' ? 'Deploying' : m.word}</span>
		<time datetime={at} title={absolute(at)}>{relative(at, now)}</time>
	{:else}Never deployed{/if}
</p>

<style>
	.face {
		display: flex;
		align-items: flex-start;
		gap: 0.625rem;
	}
	.sq {
		display: grid;
		place-items: center;
		flex: none;
		width: 2.25rem;
		height: 2.25rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--muted);
	}
	.nm {
		display: grid;
		flex: 1;
		min-width: 0;
		line-height: 1.3;
	}
	h3 {
		margin: 0;
		font-size: 0.9375rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	h3 a {
		text-decoration: none;
	}
	h3 a::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: 0.75rem;
	}
	h3 a:focus-visible {
		outline: none;
	}
	h3 a:focus-visible::after {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.kind {
		color: var(--faint);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.dots {
		position: relative;
		z-index: 1;
		display: grid;
		place-items: center;
		width: var(--target);
		min-width: var(--target);
		margin: -0.375rem -0.5rem 0 0;
		padding: 0;
		border: 0;
		background: none;
		color: var(--muted);
	}
	.dots:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	p {
		margin: 0;
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.lockmark {
		display: flex;
		align-items: center;
		gap: 0.375rem;
	}
	.lockmark :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.addr {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin-top: 0.75rem;
		color: var(--muted);
	}
	.addr.none {
		color: var(--faint);
	}
	.open {
		position: relative;
		z-index: 1;
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		min-width: 0;
		min-height: var(--target);
		margin-block: -0.5rem;
		color: var(--text);
	}
	.addr :global(.icon) {
		width: 0.875rem;
		height: 0.875rem;
		flex: none;
	}
	.st {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.5rem;
		margin-top: 0.5rem;
	}
	.asof {
		color: var(--faint);
		font-size: 0.75rem;
	}
	.uses {
		margin-top: 0.5rem;
		color: var(--muted);
	}
	.uses b {
		color: var(--text);
		font-weight: 600;
	}
	.why {
		margin-top: 0.5rem;
		font-weight: 600;
	}
	.last {
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.625rem;
		margin-top: 0.625rem;
		padding-top: 0.5rem;
		border-top: 1px solid var(--line);
		color: var(--faint);
		font-size: 0.75rem;
	}
	.last time {
		margin-left: auto;
	}
	.wrong {
		color: var(--red);
		font-weight: 600;
	}
	/* The phone's three rows: the name is cut before the state is, and the address gives way to "Locked". */
	.compact {
		flex-wrap: wrap;
		justify-content: flex-end;
		align-items: center;
		gap: 0.75rem;
	}
	.compact .nm {
		flex: 1 1 6rem;
	}
	.compact h3,
	.compact .kind {
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
	}
	.compact .dots {
		margin: 0 -0.625rem 0 -0.5rem;
	}
	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem 0.75rem;
		margin-top: 0.75rem;
	}
	.line > :global(p) {
		margin: 0;
	}
	.line > .addr {
		flex: 1 1 10rem;
		min-width: 0;
	}
	.compact ~ .last {
		margin-top: 0.75rem;
		padding-top: 0.75rem;
	}
</style>
