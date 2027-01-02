<script lang="ts">
	// The bar of a change of the way into the server that waits to be kept (plans 0050 and 0060): one component with one
	// set of words. Keep it on the page also while nothing waits: what Keep or Go back said stays, and the focus finds
	// its way back when the bar goes.
	//
	// It counts down and reads again by itself. `read` asks the server (with a time limit, see keep.ts) and answers false
	// when nothing came; the page hands the bar what the last answer said in `state`, a new object for every answer.
	import { onDestroy, tick, untrack, type Snippet } from 'svelte';
	import StatusIcon from '../StatusIcon.svelte';

	type Props = {
		/** What the last answer said: undefined or waiting false shows no bar. */
		state: { waiting: boolean; seconds: number; canKeep: boolean } | undefined;
		read: () => Promise<boolean>;
		/** What Keep or Go back said when it did not work; it is shown until the page clears it. */
		error?: string;
		/** What changed, in one sentence. */
		change?: string;
		/** Why Keep is not possible yet, "" when it is. */
		blocked?: string;
		/** Why there is no Keep at all (canKeep is false), when it is not that another session made the change. */
		backOnly?: string;
		busy: boolean;
		/** The id of the heading that takes the focus when the bar goes. */
		returnTo: string;
		/** What to check before pressing Keep. */
		children?: Snippet;
		/** Keep was pressed; stillWaiting says whether it is still worth trying. */
		onkeep: (stillWaiting: () => boolean) => void;
		onback: () => void;
	};
	let { state: answer, read, error = '', change = '', blocked = '', backOnly = '', busy, returnTo, children, onkeep, onback }: Props = $props();

	const waiting = $derived(!!answer?.waiting);
	let left = $state(0);
	let lost = $state(false);
	// Said once when the bar appears, then when a mark is crossed: a later answer may jump over it.
	let announce = $state('');
	let keepButton: HTMLButtonElement | undefined = $state();
	let timer: ReturnType<typeof setInterval> | undefined;
	let reading = false;
	let shown = false;
	onDestroy(() => clearInterval(timer));

	// A bar that stays in view must not hide what has the focus (WCAG 2.4.11): while it does, the page scrolls a focused
	// control to below it.
	let box: HTMLDivElement | undefined = $state();
	let height = $state(0);
	$effect(() => {
		const el = box;
		const h = height;
		if (!el || !h) return;
		const root = document.documentElement;
		const pad = () => {
			const room = getComputedStyle(el).position === 'sticky' ? `calc(var(--bar-height) + 1rem + ${h}px)` : '';
			root.style.scrollPaddingTop = room;
			el.style.setProperty('--room', room || '0px');
		};
		pad();
		window.addEventListener('resize', pad);
		return () => {
			window.removeEventListener('resize', pad);
			root.style.scrollPaddingTop = '';
		};
	});

	/** To the Keep button, once the bar is there. */
	export async function focus() {
		await tick();
		keepButton?.focus();
	}
	const over = $derived(left <= 0);
	const clock = $derived(`${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}`);

	function count(next: number) {
		const mark = [10, 30, 60].find((m) => left > m && next <= m && next > 0);
		if (mark) announce = `${next} seconds left to keep the change.`;
		left = next;
	}
	async function again() {
		if (reading || busy) return;
		reading = true;
		try {
			lost = !(await read()) && waiting;
		} finally {
			reading = false;
		}
	}
	async function gone() {
		await tick();
		if (waiting || document.activeElement !== document.body) return;
		const h = document.getElementById(returnTo);
		h?.setAttribute('tabindex', '-1');
		h?.focus();
	}

	$effect(() => {
		const a = answer;
		untrack(() => {
			clearInterval(timer);
			if (!a?.waiting) {
				announce = '';
				lost = false;
				if (shown) void gone();
				shown = false;
				return;
			}
			if (!shown) {
				shown = true;
				left = a.seconds;
				announce = a.canKeep ? `Keep this change? It goes back by itself in ${a.seconds} seconds.` : `A change waits. ${backOnly || 'Only the session that made it can keep it.'} It goes back by itself in ${a.seconds} seconds.`;
			} else count(a.seconds);
			lost = false;
			let n = 0;
			timer = setInterval(() => {
				count(Math.max(0, left - 1));
				if (++n % (left === 0 ? 2 : 5) === 0) void again();
			}, 1000);
		});
	});
</script>

<!-- A tab in the background counts late: ask as soon as it is seen again. -->
<svelte:document onvisibilitychange={() => document.visibilityState === 'visible' && waiting && void again()} />

{#if waiting && answer}
	<div class="keep" role="group" aria-label="Keep this change" data-testid="keep-bar" bind:this={box} bind:offsetHeight={height}>
		<p>
			<StatusIcon name="warn" /> <b>Keep this change?</b>
			{#if change}<span>{change}</span>{/if}
			{#if !over}<span>It goes back by itself in <span class="clock">{clock}</span>.</span>{/if}
		</p>
		<div class="btns">
			{#if answer.canKeep}<button type="button" class="primary" bind:this={keepButton} onclick={() => !busy && !blocked && !over && onkeep(() => left > 0)} aria-disabled={busy || blocked || over ? 'true' : undefined} aria-describedby={blocked ? 'keep-blocked' : undefined}>Keep</button>{/if}
			<button type="button" onclick={() => !busy && onback()} aria-disabled={busy ? 'true' : undefined}>Go back</button>
		</div>
		{#if !answer.canKeep}<p class="full">{backOnly || 'Another session made this change. Only it can keep it. You can press Go back.'}</p>{/if}
		{#if blocked}<p class="full" id="keep-blocked">{blocked}</p>{/if}
		{#if children && answer.canKeep}<div class="full">{@render children()}</div>{/if}
		<div class="full" role="alert">
			{#if over}<p><StatusIcon name="info" /> The time is over. Waiting for the server to say what happened.</p>
			{:else if lost}<p><StatusIcon name="error" /> ServerDock is not answering. Whether the change was kept is not known. If it was not, it goes back by itself.</p>{/if}
			{#if error}<p class="note"><StatusIcon name="error" /> {error}</p>{/if}
		</div>
	</div>
{/if}
<p class="sr" role="status">{announce}</p>
<div role="alert">{#if error && !waiting}<p class="note"><StatusIcon name="error" /> {error}</p>{/if}</div>

<style>
	.keep {
		position: sticky;
		top: calc(var(--bar-height) + 0.5rem);
		z-index: 6;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.keep p {
		margin: 0;
	}
	/* What is in the bar is in view already: the room made for the rest of the page does not move the page for it. */
	.keep :global(:is(a, button, input)) {
		scroll-margin-top: calc(-1 * var(--room, 0px));
	}
	/* A long word breaks rather than making the bar wider than a small phone with large text. */
	.full {
		flex-basis: 100%;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.clock {
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}
	.btns {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	/* With the steps of a test in it the bar is hundreds of pixels high and would hide what has the focus (WCAG 2.4.11). */
	.keep:has(:global(ol)) {
		position: static;
	}
	/* On a small screen or at high zoom a bar that stays in view would cover the page. */
	@media (max-width: 40rem), (max-height: 40rem) {
		.keep {
			position: static;
		}
	}
</style>
