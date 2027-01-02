<script lang="ts" module>
	import type { NavIcon } from './Icon.svelte';
	export type MenuEntry =
		| 'separator'
		| {
				label: string;
				icon?: NavIcon;
				hint?: string;
				href?: string;
				/** The link opens in a new tab. */
				external?: boolean;
				danger?: boolean;
				disabled?: boolean;
				/** Why a disabled item is disabled: it is shown, and the item can then be reached with the keyboard. */
				why?: string;
				onpick?: () => void;
		  };
</script>

<script lang="ts">
	// A button that opens a short menu of actions and links. Escape, a press outside and focus leaving close it; the arrow
	// keys move between the items. The list is placed from the button's measured position, so a scrolling table never cuts it.
	import { tick } from 'svelte';
	import Icon from './Icon.svelte';

	type Props = {
		/** The words of the button, or of an icon-only button for screen readers. */
		label: string;
		/** What the button is about, for screen readers: the same words stand on every row of a list. */
		about?: string;
		items: MenuEntry[];
		/** A "⋯" button for one row of a list. */
		compact?: boolean;
		icon?: NavIcon;
		/** A line under the items. */
		note?: string;
		/** Runs as the menu opens (to read what its hints say). */
		onopen?: () => void;
	};
	let { label, about = '', items, compact = false, icon, note, onopen }: Props = $props();
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	let list: HTMLElement | undefined = $state();
	const uid = $props.id();

	// A "⋯" of one entry would only hide it: the entry is then the button itself.
	const only = $derived(compact && items.length === 1 && items[0] !== 'separator' ? items[0] : undefined);
	const whose = $derived(label.replace(/^(Actions|More) for /, ''));

	/** A side of the button with less room than this is not used: the menu then covers the button. */
	const LEAST = 132;
	function place() {
		if (!button || !list) return;
		const b = button.getBoundingClientRect();
		const scrolled = list.scrollTop;
		list.style.removeProperty('max-height');
		const { offsetWidth: w, offsetHeight: h } = list;
		const vw = document.documentElement.clientWidth;
		const left = Math.max(8, Math.min(b.right - w, vw - w - 8));
		const below = innerHeight - b.bottom - 6 - 8;
		const above = b.top - 6 - 8;
		// Below if it fits, else above if it fits, else the larger of the two, as high as it is, and scrolled.
		const down = h <= below || (h > above && below >= above);
		let room = down ? below : above;
		let top = down ? b.bottom + 6 : b.top - 6 - Math.min(h, room);
		if (h > room && room < LEAST) [room, top] = [innerHeight - 16, 8];
		list.style.setProperty('left', `${left}px`);
		list.style.setProperty('top', `${Math.max(8, top)}px`);
		list.style.setProperty('max-height', `${room}px`);
		list.scrollTop = scrolled;
	}
	async function toggle() {
		open = !open;
		if (!open) return;
		onopen?.();
		await tick();
		place();
	}
	// What the menu says can arrive after it opened and make it wider.
	$effect(() => {
		void items;
		if (open) void tick().then(place);
	});
	/** A page opened in a new tab leaves this one as it is: focus must not go with the closed menu. */
	function follow(external?: boolean) {
		if (external) button?.focus();
		open = false;
	}
	const controls = () => [...(list?.querySelectorAll<HTMLElement>('a, button:not(:disabled)') ?? [])];
	function keydown(e: KeyboardEvent) {
		if (!open) return;
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			open = false;
			button?.focus();
		} else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			e.preventDefault();
			const all = controls();
			const at = all.indexOf(document.activeElement as HTMLElement);
			const next = at < 0 ? (e.key === 'ArrowDown' ? 0 : all.length - 1) : (at + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length;
			all[next]?.focus();
		}
	}
	const outside = (e: PointerEvent) => {
		if (open && !(root && e.composedPath().includes(root))) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
	function pick(run?: () => void) {
		open = false;
		button?.focus(); // a dialog that opens now gives focus back here
		run?.();
	}
</script>

<svelte:window onpointerdown={outside} onresize={() => (open = false)} onscroll={() => open && place()} />

{#snippet words(text: string)}{text}<span class="sr">: {whose}{about ? ` ${about}` : ''}</span>{/snippet}

{#if only?.href}
	<a class="button only" href={only.href} target={only.external ? '_blank' : undefined} rel={only.external ? 'noopener noreferrer' : undefined}>{@render words(only.label)}</a>
{:else if only}
	<button type="button" class="only" aria-disabled={only.disabled ? 'true' : undefined} title={only.disabled ? only.why : undefined} onclick={() => !only.disabled && only.onpick?.()}>{@render words(only.label)}</button>
{:else}
<!-- svelte-ignore a11y_no_static_element_interactions (Escape, arrows and focus leaving, of the controls inside) -->
<div class={['menu-button-root', { compact }]} bind:this={root} onkeydown={keydown} onfocusout={left}>
	<button type="button" class="trigger" bind:this={button} aria-expanded={open} aria-controls="{uid}-menu" onclick={toggle}>
		{#if compact}<Icon name="more" /><span class="sr">{label}</span>
		{:else}{#if icon}<Icon name={icon} />{/if}<span>{label}{#if about}<span class="sr">{' '}{about}</span>{/if}</span><Icon name="chevron" />{/if}
	</button>
	{#if open}
		<div class="pop" id="{uid}-menu" bind:this={list}>
			<ul role="list" aria-label={about ? `${label} ${about}` : label}>
				{#each items as it, i (i)}
					{#if it === 'separator'}
						<li class="sep" aria-hidden="true"></li>
					{:else if it.href}
						<li><a href={it.href} target={it.external ? '_blank' : undefined} rel={it.external ? 'noopener noreferrer' : undefined} class={{ danger: it.danger }} onclick={() => follow(it.external)}>{#if it.icon}<Icon name={it.icon} />{/if}<span class="l">{it.label}{#if it.external}<span class="sr"> (opens in a new tab)</span>{/if}</span>{#if it.hint}<span class="h">{it.hint}</span>{/if}</a></li>
					{:else}
						<li><button type="button" class={{ danger: it.danger }} disabled={it.disabled && !it.why} aria-disabled={it.disabled && it.why ? 'true' : undefined} onclick={() => !it.disabled && pick(it.onpick)}>{#if it.icon}<Icon name={it.icon} />{/if}<span class="l">{it.label}{#if it.disabled && it.why}<span class="why">{it.why}</span>{/if}</span>{#if it.hint}<span class="h">{it.hint}</span>{/if}</button></li>
					{/if}
				{/each}
			</ul>
			{#if note}<p>{note}</p>{/if}
		</div>
	{/if}
</div>
{/if}

<style>
	.only {
		white-space: nowrap;
	}
	.trigger {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
		width: 100%;
		white-space: nowrap;
	}
	.compact .trigger {
		width: var(--target);
		padding: 0;
	}
	.trigger :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.compact .trigger :global(.icon) {
		width: 1.125rem;
		height: 1.125rem;
	}
	.pop {
		position: fixed;
		top: 0;
		left: 0;
		z-index: 30;
		width: max-content;
		min-width: 13rem;
		max-width: min(20rem, calc(100vw - 1rem));
		max-height: calc(100dvh - 1rem);
		overflow-y: auto;
		padding: 0.375rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
		text-align: left;
		font-size: 0.875rem;
		font-weight: 400;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li a,
	li button {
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
	li a:hover,
	li button:hover:not(:disabled, [aria-disabled='true']) {
		background: var(--surface-2);
	}
	li button:disabled,
	li button[aria-disabled='true'] {
		color: var(--faint);
	}
	.why {
		display: block;
		font-size: 0.8125rem;
		font-weight: 400;
	}
	@media (forced-colors: active) {
		li button[aria-disabled='true'] {
			color: GrayText;
		}
	}
	li :global(.icon) {
		width: 1rem;
		height: 1rem;
	}
	.l {
		flex: 1;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.h {
		padding-left: 1rem;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	li .danger {
		color: var(--danger);
	}
	.sep {
		margin: 0.375rem 0.25rem;
		border-top: 1px solid var(--line-2);
	}
	p {
		margin: 0.375rem 0 0;
		padding: 0.5rem 0.625rem 0.25rem;
		border-top: 1px solid var(--line-2);
		color: var(--faint);
		font-size: 0.8125rem;
		max-width: 16rem;
	}
</style>
