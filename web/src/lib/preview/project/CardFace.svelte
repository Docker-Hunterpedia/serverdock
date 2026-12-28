<script lang="ts">
	// What a service's card says, on the canvas and in the grid. The name's link covers the whole card; "⋯" stays above it.
	import { serviceHref, serviceMenu } from './actions';
	import PIcon from './PIcon.svelte';
	import StateWord from './StateWord.svelte';
	import { deployLine, type Service } from './state.svelte';

	let { s, describedby, onkeydown, onclick }: { s: Service; describedby?: string; onkeydown?: (e: KeyboardEvent) => void; onclick?: (e: MouseEvent) => void } = $props();
	const domain = $derived(s.domains.find((d) => d.on)?.name ?? '');
	const icon = $derived(s.name === 'mailer' ? 'image' : s.kind);

	function keys(e: KeyboardEvent) {
		if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
			e.preventDefault();
			const link = e.currentTarget as HTMLElement;
			serviceMenu(s.name, link.closest<HTMLElement>('[data-card]')!, link);
		} else onkeydown?.(e);
	}
</script>

<div class="face">
	<span class="sq" aria-hidden="true"><PIcon name={icon} /></span>
	<div class="nm">
		<a href={serviceHref(s.name)} draggable="false" data-open aria-describedby={describedby} onkeydown={keys} {onclick}>{s.name}</a>
		<span class="type">{s.type}</span>
	</div>
	<button type="button" class="dots" aria-haspopup="menu" onclick={(e) => serviceMenu(s.name, e.currentTarget)}><PIcon name="more" /><span class="sr">Actions for {s.name}</span></button>
</div>
<p class="addr" class:none={!domain}>{#if domain}<PIcon name="globe" /><span>{domain}</span>{:else}<span>Not exposed</span>{/if}</p>
<p class="st"><StateWord state={s.state} /></p>
<p class="last">{s.deploy ? deployLine(s) : 'Never deployed'}</p>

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
	a {
		font-size: 0.9375rem;
		font-weight: 600;
		text-decoration: none;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	a::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: 0.75rem;
	}
	a:focus-visible {
		outline: none;
	}
	a:focus-visible::after {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.type {
		color: var(--faint);
		font-size: 0.8125rem;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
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
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.addr {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		margin-top: 0.75rem;
		color: var(--muted);
	}
	.addr span {
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.addr.none {
		color: var(--faint);
	}
	.st {
		margin-top: 0.5rem;
	}
	.last {
		margin-top: 0.625rem;
		padding-top: 0.5rem;
		border-top: 1px solid var(--line);
		color: var(--faint);
		font-size: 0.75rem;
	}
</style>
