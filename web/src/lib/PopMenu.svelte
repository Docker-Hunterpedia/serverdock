<script lang="ts">
	// The menu of popmenu.svelte.ts: arrows, Home and End move; Escape and Tab close it and give focus back.
	import { tick } from 'svelte';
	import { beforeNavigate } from '$app/navigation';
	import Icon from './Icon.svelte';
	import { closeMenu, popmenu } from './popmenu.svelte';

	let el: HTMLElement | undefined = $state();
	beforeNavigate(() => closeMenu(false));

	$effect(() => {
		void popmenu.items;
		if (!popmenu.open) return;
		void tick().then(() => {
			if (!el) return;
			const { offsetWidth: w, offsetHeight: h } = el;
			const vw = document.documentElement.clientWidth;
			const a = popmenu.anchor;
			// Under a button the menu ends at the button's right edge, or starts at its left edge when there is no room.
			let left = a ? (a.right - w >= 8 ? a.right - w : a.left) : popmenu.at.x;
			let top = popmenu.at.y;
			if (top + h > innerHeight - 8) top = a ? a.top - h - 6 : popmenu.at.y - h;
			el.style.setProperty('left', `${Math.max(8, Math.min(left, vw - w - 8))}px`);
			el.style.setProperty('top', `${Math.max(8, Math.min(top, innerHeight - h - 8))}px`);
			el.querySelector<HTMLElement>('[role="menuitem"]')?.focus({ preventScroll: true });
		});
	});

	function keydown(e: KeyboardEvent) {
		const all = [...(el?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])];
		const at = all.indexOf(document.activeElement as HTMLElement);
		const go = (i: number) => {
			e.preventDefault();
			all[(i + all.length) % all.length]?.focus();
		};
		e.stopPropagation();
		if (e.key === 'ArrowDown') go(at + 1);
		else if (e.key === 'ArrowUp') go(at - 1);
		else if (e.key === 'Home') go(0);
		else if (e.key === 'End') go(all.length - 1);
		else if (e.key === 'Escape' || e.key === 'Tab') {
			e.preventDefault();
			closeMenu(true);
		}
	}
	const outside = (e: PointerEvent) => {
		if (popmenu.open && !el?.contains(e.target as Node) && !popmenu.from?.contains(e.target as Node)) closeMenu(false);
	};
</script>

<svelte:window onpointerdowncapture={outside} onresize={() => closeMenu(false)} />

{#if popmenu.open}
	<!-- svelte-ignore a11y_interactive_supports_focus (focus is on its items) -->
	<div class="pm" role="menu" aria-label={popmenu.label} bind:this={el} onkeydown={keydown} oncontextmenu={(e) => e.preventDefault()}>
		{#each popmenu.items as it, i (i)}
			{#if it === 'separator'}
				<div class="sep" role="separator"></div>
			{:else if it.href}
				<a href={it.href} role="menuitem" tabindex="-1" class={{ danger: it.danger }} onclick={() => closeMenu(false)}>{#if it.icon}<Icon name={it.icon} />{/if}<span class="l">{it.label}</span>{#if it.hint}<span class="h">{it.hint}</span>{/if}</a>
			{:else}
				<button
					type="button"
					role="menuitem"
					tabindex="-1"
					class={{ danger: it.danger }}
					disabled={it.disabled}
					onclick={() => {
						closeMenu(true); // a dialog that opens now gives focus back to what opened the menu
						it.onpick?.();
					}}>{#if it.icon}<Icon name={it.icon} />{/if}<span class="l">{it.label}</span>{#if it.hint}<span class="h">{it.hint}</span>{/if}</button>
			{/if}
		{/each}
	</div>
{/if}

<style>
	.pm {
		position: fixed;
		top: 0;
		left: 0;
		z-index: 30;
		display: grid;
		width: max-content;
		min-width: 13rem;
		max-width: min(20rem, calc(100vw - 1rem));
		max-height: calc(100dvh - 1rem);
		overflow-y: auto;
		padding: 0.375rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
		font-size: 0.875rem;
	}
	a,
	button {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		width: 100%;
		min-height: var(--target);
		padding: 0 0.625rem;
		border: 0;
		border-radius: 0.4375rem;
		background: none;
		color: var(--text);
		font-weight: 500;
		text-align: left;
		text-decoration: none;
	}
	a:hover,
	a:focus,
	button:hover:not(:disabled),
	button:focus {
		background: var(--surface-2);
	}
	a:focus-visible,
	button:focus-visible {
		outline-offset: -3px;
	}
	button:disabled {
		color: var(--faint);
	}
	.pm :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.l {
		flex: 1;
	}
	.h {
		padding-left: 1rem;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.danger {
		color: var(--danger);
	}
	.sep {
		margin: 0.375rem 0.25rem;
		border-top: 1px solid var(--line-2);
	}
</style>
