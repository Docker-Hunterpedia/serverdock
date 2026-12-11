<script lang="ts">
	// One build's output. It asks builds.log once, and again every second only while the server says the build is
	// still live and the page is visible (no timer otherwise: nothing polls while the build is over or the tab is hidden).
	// The block is a focusable, scrollable group like the deploy log; it is not an aria-live region (a build prints
	// hundreds of lines): the end of the build is said once, by the page.
	import { onDestroy, tick, untrack } from 'svelte';
	import { getBuildLog } from './builds';
	import { loadErrorMessage } from './services';

	type Props = { service: string; number: number; headingId: string; onfinished?: () => void };
	let { service, number, headingId, onfinished }: Props = $props();

	let text = $state('');
	let next = 0;
	let live = $state(false);
	let kept = $state(true);
	let truncated = $state(false);
	let loaded = $state(false);
	let failure: string | null = $state(null);
	let box: HTMLElement | undefined = $state();
	// Follow on: new lines scroll the log to its end (when the reader is already there). Off: nothing moves.
	let follow = $state(true);
	const afterId = $derived(`build-log-after-${number}`);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let ctrl: AbortController | undefined;
	let visible = typeof document === 'undefined' || document.visibilityState !== 'hidden';

	function stop() {
		clearTimeout(timer);
		timer = undefined;
		ctrl?.abort();
	}

	async function pull(ref: string, n: number) {
		stop();
		const c = (ctrl = new AbortController());
		try {
			const out = await getBuildLog(ref, n, next, c.signal);
			if (c !== ctrl) return;
			const wasLive = live;
			const atEnd = follow && (!box || box.scrollHeight - box.scrollTop - box.clientHeight < 24);
			text += out.text;
			next = out.next;
			live = out.live;
			kept = out.kept;
			truncated = out.truncated || truncated;
			loaded = true;
			failure = null;
			if (atEnd) {
				await tick();
				if (box && follow) box.scrollTop = box.scrollHeight;
			}
			if (live && visible) timer = setTimeout(() => void pull(ref, n), 1000);
			else if (wasLive && !live) onfinished?.();
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			failure = msg;
			loaded = true;
			live = false; // no retry loop: the button asks again
		}
	}

	// A new build selected (or another service): start from nothing.
	$effect(() => {
		const ref = service;
		const n = number;
		untrack(() => {
			stop();
			text = '';
			next = 0;
			live = false;
			kept = true;
			truncated = false;
			loaded = false;
			failure = null;
			void pull(ref, n);
		});
		return stop;
	});

	function onVisibility() {
		visible = document.visibilityState !== 'hidden';
		if (!visible) {
			clearTimeout(timer);
			timer = undefined;
		} else if (live && !timer) void pull(service, number);
	}
	$effect(() => {
		document.addEventListener('visibilitychange', onVisibility);
		return () => document.removeEventListener('visibilitychange', onVisibility);
	});
	onDestroy(stop);

	async function toggleFollow() {
		follow = !follow;
		if (follow) {
			await tick();
			if (box) box.scrollTop = box.scrollHeight;
		}
	}

	function skipLog(e: MouseEvent) {
		e.preventDefault();
		document.getElementById(afterId)?.focus();
	}
</script>

{#if !loaded}
	<p class="note">Loading the log…</p>
{:else if failure}
	<p class="note" data-testid="build-log-message"><span aria-hidden="true">◌</span> Status unknown: could not read the log. {failure}</p>
	<p><button type="button" onclick={() => void pull(service, number)}>Try again</button></p>
{:else if !kept}
	<p class="note" data-testid="build-log-message">The log of this build is no longer kept: ServerDock keeps the output of the newest 10 builds of a service.</p>
{:else}
	{#if truncated}<p class="note" data-testid="build-log-truncated">The build printed more than 256 KiB: only the newest part is shown.</p>{/if}
	{#if live}<p class="hint" data-testid="build-log-live"><span aria-hidden="true">…</span> The build is running. This log updates every second while this page is open.</p>{/if}
	<p class="tools">
		<!-- A toggle keeps one name; the pressed state (and a visible mark) says whether it is on. -->
		<button type="button" class="follow" aria-pressed={follow} data-testid="build-log-follow" onclick={() => void toggleFollow()}><span class="mark" aria-hidden="true">{follow ? '●' : '○'}</span>Follow the log</button>
		<span class="hint">{follow ? 'On: new lines scroll the log to its end. Press to stop following.' : 'Off: the log stays where you scrolled it.'}</span>
	</p>
	<div class="logbox">
		<a class="skip-log" href="#{afterId}" data-testid="build-log-skip" onclick={skipLog}>Skip the build log</a>
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log must be reachable by keyboard) -->
		<pre class="log" tabindex="0" role="group" aria-labelledby={headingId} bind:this={box} data-testid="build-log">{text || (live ? '(no output yet)' : '(the build printed nothing)')}</pre>
		<p id={afterId} class="after" tabindex="-1" data-testid="build-log-after">End of the build log.</p>
	</div>
{/if}

<style>
	/* The same block as the deploy log: dark in every theme, its own scroller; long lines scroll, never wrap. */
	pre.log {
		margin: 0 0 0.75rem;
		padding: 0.875rem 1rem;
		max-height: 20rem;
		overflow: auto;
		white-space: pre;
		font: 0.8125rem/1.65 var(--mono);
		background: var(--code-bg);
		color: var(--code-text);
		border: 1px solid var(--field);
		border-radius: 0.625rem;
	}
	.tools {
		margin: 0 0 0.5rem;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}
	.mark {
		margin-inline-end: 0.4em;
	}
	.follow[aria-pressed='true'] {
		border-width: 2px;
	}
	/* A skip link past the log: hidden until it has focus, then in the flow above the log. */
	.logbox {
		position: relative;
	}
	.skip-log {
		position: absolute;
		left: -100vw;
	}
	.skip-log:focus {
		position: static;
		margin: 0 0 0.5rem;
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		padding: 0 0.75rem;
		background: var(--bg);
		color: var(--text);
		border: 2px solid var(--field);
		border-radius: 0.5rem;
	}
	.after {
		margin: 0 0 0.75rem;
		font-size: 0.875rem;
		color: var(--muted);
	}
	/* The focus ring stays visible in forced colours (system Highlight, never removed). */
	@media (forced-colors: active) {
		pre.log:focus-visible,
		.skip-log:focus-visible,
		.after:focus {
			outline: var(--focus-width) solid Highlight;
			outline-offset: 2px;
		}
	}
</style>
