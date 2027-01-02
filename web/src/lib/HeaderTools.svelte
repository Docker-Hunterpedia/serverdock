<script lang="ts">
	// The right side of the header: the search, the time and the bell. A phone's bar has its own search and no clock: only the bell.
	import { onMount, tick } from 'svelte';
	import type BellPanel from './BellPanel.svelte';
	import Icon from './Icon.svelte';
	import { waiting } from './waiting.svelte';

	let { openSearch, mac, path, bare = false }: { openSearch: () => void; mac: boolean; path: string; bare?: boolean } = $props();

	// Hours and minutes in UTC: one timeout to the next full minute, none while the page is hidden.
	let now = $state(new Date());
	onMount(() => {
		if (bare) return;
		let timer: ReturnType<typeof setTimeout> | undefined;
		const tickClock = () => {
			clearTimeout(timer);
			if (document.visibilityState !== 'visible') return;
			now = new Date();
			timer = setTimeout(tickClock, 60_000 - (Date.now() % 60_000));
		};
		tickClock();
		document.addEventListener('visibilitychange', tickClock);
		return () => {
			clearTimeout(timer);
			document.removeEventListener('visibilitychange', tickClock);
		};
	});

	let Panel: typeof BellPanel | undefined = $state();
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	$effect(() => {
		void path;
		open = false;
	});
	async function toggle() {
		open = !open;
		if (open && !Panel) {
			Panel = (await import('./BellPanel.svelte')).default;
			await tick();
		}
	}
	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		open = false;
		button?.focus();
	}
	const outside = (e: PointerEvent) => {
		if (!open || root?.contains(e.target as Node)) return;
		const had = root?.contains(document.activeElement);
		open = false;
		if (had) button?.focus();
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

<div class="tools">
	{#if !bare}
	<button type="button" class="search" onclick={openSearch} title="Search or jump to ({mac ? '⌘' : 'Ctrl '}K)"><Icon name="search" /><span class="word" aria-hidden="true">Search...</span><span class="keys" aria-hidden="true"><kbd>{mac ? '⌘' : 'Ctrl'}</kbd><kbd>K</kbd></span><span class="sr">Search or jump to…</span></button>
	<time datetime={now.toISOString()} title="ServerDock shows times in UTC">{now.toISOString().slice(11, 16)} UTC</time>
	{/if}
	<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the controls inside) -->
	<div class="bell" bind:this={root} onkeydown={keydown} onfocusout={left}>
		<button type="button" class={["icon-only", { quiet: bare }]} bind:this={button} aria-expanded={open} onclick={toggle} title="Notices"><Icon name="bell" /><span class="sr">Notices{waiting.n ? ', something waits' : ''}</span>{#if waiting.n}<span class="new" aria-hidden="true"></span>{/if}</button>
		{#if open && Panel}<Panel />{/if}
	</div>
</div>

<style>
	.tools {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.search {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-width: 13rem;
		padding: 0 0.5rem 0 0.75rem;
		background: var(--panel);
		color: var(--muted);
		font-weight: 500;
	}
	.word {
		margin-right: auto;
	}
	.keys {
		display: flex;
		gap: 0.1875rem;
	}
	kbd {
		min-width: 1.25rem;
		padding: 0 0.3125rem;
		border: 1px solid var(--line-2);
		border-radius: 0.25rem;
		font: inherit;
		font-size: 0.75rem;
		text-align: center;
	}
	time {
		color: var(--muted);
		font-size: 0.8125rem;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.bell {
		position: relative;
	}
	.bell > button {
		position: relative;
	}
	.new {
		position: absolute;
		top: 0.4375rem;
		right: 0.4375rem;
		width: 0;
		height: 0;
		border: 0.25rem solid var(--red);
		border-radius: 50%;
	}
	/* On a phone the panel takes the width of the screen, under the bar. */
	@media (max-width: 56.24rem) {
		.bell {
			position: static;
		}
		/* As quiet as the search and the menu beside it. */
		.bell > button {
			border-color: transparent;
			background: none;
		}
		.bell :global(.pop) {
			position: fixed;
			top: 3.5rem;
			right: 0.5rem;
			left: 0.5rem;
			width: auto;
			max-height: calc(100dvh - 4.5rem);
		}
	}
	@media (max-width: 70rem) {
		.search {
			min-width: 0;
		}
		.keys {
			display: none;
		}
	}
</style>
