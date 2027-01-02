<script lang="ts">
	import { screen } from './screen.svelte';
	// A project on the home page: the whole card is the link. Every service is a chip with the mark of its state; the state's
	// word is there for screen readers and as the chip's title.
	import Mark from './Mark.svelte';
	import MoreMenu from './MoreMenu.svelte';
	import { isAdmin } from './me.svelte';
	import { previewsPath } from './previews';
	import StatusIcon from './StatusIcon.svelte';
	import { projectPath } from './nav';
	import type { Project } from './projects';
	import { stateInfo } from './services';
	import { isDeploying } from './serviceslist';
	import { relative } from './time';
	import UseFigure from './UseFigure.svelte';
	import type { Use } from './usage';

	let { p, now, use }: { p: Project; now: number; use?: Use } = $props();
	const MAX = 6;
	const more = $derived([
		{ href: `/services/environments?project=${encodeURIComponent(p.name)}`, label: 'Environments', icon: 'list' as const },
		{ href: previewsPath(p.name), label: 'Previews', icon: 'eye' as const },
		...(isAdmin() ? [{ href: `/services/clone?project=${encodeURIComponent(p.name)}`, label: 'Copy project', icon: 'pkg' as const }] : [])
	]);
	const idle = $derived(p.server === 'local' && p.services.length > 0 && !p.deploying && !p.services.some((s) => stateInfo(s.state).symbol === '●'));
	const several = (n: number, one: string) => `${n} ${n === 1 ? one : `${one}s`}`;
</script>

<div class={['pc', { bad: p.bad > 0 }]} data-project={p.name}>
	<div class="top">
		<span class="sq" aria-hidden="true">{p.name.replace(/[^a-z0-9]/gi, '').slice(0, 2).toUpperCase()}</span>
		<div class="name">
			<h2><a href="{projectPath(p.name)}{screen.wide ? '' : '/grid'}">{p.title || p.name}</a>{#if p.title}<span class="addr">{p.name}</span>{/if}</h2>
			{#if p.bad}<span class="flag"><StatusIcon name="warn" /> {p.bad} {p.bad === 1 ? 'needs' : 'need'} attention</span>{:else if p.deploying}<span class="flag">Deploying</span>{/if}
		</div>
		<MoreMenu label="More for {p.name}" items={more} />
	</div>
	<ul class="svcs" role="list">
		{#each p.services.slice(0, MAX) as s (s.service)}
			{const m = $derived(isDeploying(s) ? { symbol: '…', word: 'Deploying' } : stateInfo(s.state))}
			<li title={m.word}><span class={{ 'icon-ok': m.symbol === '●' }}><Mark symbol={m.symbol} icon={m.icon} /></span> {s.name}<span class="sr">: {m.word}</span></li>
		{/each}
		{#if p.services.length > MAX}<li>+{p.services.length - MAX} more</li>{/if}
	</ul>
	{#if use}
		<dl class="uses"><div><dt>CPU</dt><dd><UseFigure {use} what="cpu" /></dd></div><div><dt>Memory</dt><dd><UseFigure {use} what="mem" /></dd></div></dl>
	{:else if idle}<p class="uses">Nothing is running</p>{/if}
	<p class="foot">
		<span>{several(p.total, 'service')} · {several(p.environments, 'env')}<span class="sr">ironments</span>{#if p.server !== 'local'}{' · '}{p.server}{/if}</span>
		<span>{p.last ? relative(p.last, now) : 'Never deployed'}</span>
	</p>
</div>

<style>
	.pc {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
		height: 100%;
		padding: 0.875rem 0.875rem 0.75rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	.addr {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.pc:hover {
		border-color: var(--field);
	}
	.top {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.75rem;
	}
	.sq {
		display: grid;
		place-items: center;
		width: 2.25rem;
		height: 2.25rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--muted);
		font-size: 0.75rem;
		font-weight: 650;
	}
	.name {
		display: flex;
		flex: 1 1 5rem;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.125rem 0.75rem;
		min-width: 0;
	}
	h2 {
		min-width: 0;
		margin: 0;
		font-size: 1rem;
		font-weight: 600;
		letter-spacing: -0.01em;
		overflow-wrap: anywhere;
	}
	h2 a {
		text-decoration: none;
	}
	h2 a::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: 0.625rem;
	}
	h2 a:focus-visible {
		outline: none;
	}
	h2 a:focus-visible::after {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.flag {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.svcs {
		display: flex;
		flex-wrap: wrap;
		align-content: flex-start;
		gap: 0.375rem;
		flex: 1;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.svcs li {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		max-width: 100%;
		padding: 0.125rem 0.5rem;
		border: 1px solid var(--line);
		border-radius: 0.375rem;
		background: var(--surface-soft);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.uses,
	.uses div {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 1.25rem;
		min-height: 1.375rem;
		margin: 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.uses div {
		gap: 0.5rem;
	}
	dd {
		display: flex;
		margin: 0;
		color: var(--text);
		font-weight: 600;
	}
	.foot {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: 0 0.75rem;
		margin: 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
