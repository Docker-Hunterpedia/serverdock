<script lang="ts">
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	// One move (plan 0046 A): where it stands, read again while it is being worked on and the tab
	// is seen, and cancelled from here. It can be left and opened again.
	import { beforeNavigate } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import { ApiError } from '../../../../lib/api';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import GoBack from '../../../../lib/GoBack.svelte';
	import { bytes } from '../../../../lib/docker';
	import { cancelMove, downFor, getMove, isOpen, serverWord, stateWords, type Move } from '../../../../lib/moves';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import { deployPath, loadErrorMessage, mutationMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	const POLL_MS = 3000;
	const id = $derived(Number(page.params.id));
	let move: Move | undefined = $state();
	let loadError = $state('');
	let status = $state('');
	/** What the server said when going back was queued: it stays on the page. */
	let backNote = $state('');
	let alert: string | null = $state(null);
	let busy = $state(false);
	let cancelling = $state(false);
	let alerts: Alerts | undefined = $state();
	let dialog: ConfirmDialog | undefined = $state();
	let heading: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let gone = false;

	async function load() {
		clearTimeout(timer);
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const before = move;
		try {
			const out = await getMove(id, c.signal);
			if (c !== ctrl) return;
			// Focus is in the card or on the page itself: a button that goes must not drop it.
			const here = !document.activeElement || document.activeElement === document.body || !!document.activeElement.closest('[data-testid="move-state"]');
			move = out;
			const again = loadError ? 'Read again. ' : '';
			loadError = '';
			// Said once, when what it says changes: the word, what it waits for.
			if (before && (stateWords(before).word !== stateWords(out).word || (out.step && before.step !== out.step)))
				status = `${again}${stateWords(out).word}. ${stateWords(out).text}${out.reason ? ` ${out.reason}` : ''}${out.step ? ` ${out.step}.` : ''}${(out.state === 'switched' || out.state === 'returned') && out.waiting_names?.length ? ' Some domains still need a DNS change, see below.' : ''}`;
			else if (again) status = again.trim();
			// A question about what has moved on is not asked any more.
			if (before && before.state !== out.state) dialog?.close();
			if (!isOpen(out.state)) {
				cancelling = false;
				if (before && isOpen(before.state) && here) {
					await tick();
					heading?.focus();
				}
			}
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				if (!loadError) status = `Status unknown: ${msg}`;
				loadError = msg;
			}
			// Refused or gone: asking again changes nothing.
			if (e instanceof ApiError && (e.status === 403 || e.status === 404)) return;
		}
		// Read again only while there is something to wait for and someone looking.
		if (!gone && document.visibilityState !== 'hidden' && move && isOpen(move.state)) timer = setTimeout(load, POLL_MS);
	}
	const seen = () => document.visibilityState !== 'hidden' && void load();
	onMount(() => {
		document.addEventListener('visibilitychange', seen);
	});
	// The page is the same component for every move: another number in the address starts over,
	// and an open question about the last one goes.
	$effect(() => {
		void id;
		untrack(() => {
			move = undefined;
			loadError = '';
			status = '';
			backNote = '';
			alert = null;
			cancelling = false;
			void load();
		});
	});
	beforeNavigate(() => dialog?.close());
	onDestroy(() => {
		gone = true;
		clearTimeout(timer);
		ctrl?.abort();
		document.removeEventListener('visibilitychange', seen);
		dialog?.close();
	});

	async function cancel() {
		if (busy || cancelling || !move) return;
		// The move the question is about, whatever the address says by the time it is answered.
		const of = move.id;
		const back = move.state === 'returning';
		const stop = back ? 'Stop going back' : copy ? 'Stop the copy' : 'Stop the move';
		const ok = await dialog?.ask({
			title: `${stop}?`,
			lines: [
				back
					? `The app stays switched to ${serverWord(move.to_server)}.`
					: copy
						? `The original is not touched. The new app is deleted again; if ${serverWord(move.to_server)} is away, at its next sync.`
						: `Nothing is switched. If the app was stopped, it is started on ${serverWord(move.from_server)} again, once that server is connected.`
			],
			confirm: stop
		});
		if (!ok) return;
		busy = true;
		alert = null;
		try {
			const out = await cancelMove(of);
			if (of !== id) return;
			cancelling = out.status === 'cancelling';
			status = cancelling ? 'Stopping: it ends at its next safe point.' : 'Stopped.';
			await load();
			await tick();
			heading?.focus();
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (of !== id) return;
			const msg = await mutationMessage(e);
			if (msg !== undefined) {
				alert = e.code === 'network' ? 'The connection was lost. It may or may not have been stopped: the page reads it again.' : `Not stopped: ${msg}`;
				await load();
				await tick();
				alerts?.focus();
			}
		} finally {
			busy = false;
		}
	}

	/** The way back was queued: the card above says from here how it goes. */
	async function wentBack(of: number, notice: string) {
		if (of !== id) return;
		backNote = notice;
		await load();
		status = `Going back was started. ${notice}`;
		await tick();
		heading?.focus();
	}

	const copy = $derived(move?.mode === 'copy');
	const words = $derived(move ? stateWords(move) : undefined);
	const follow = $derived(move && (move.state === 'preparing' || move.state === 'running') && move.to ? move.to.split('/') : undefined);
</script>

<svelte:head>
	<title>Move · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>{copy ? 'Copy' : 'Move'} of an app</PageHeading>
		{#if move}<p class="sub"><a href="/moves">All moves</a> · Started {absolute(move.created_at)}: <code>{move.from || `${move.from_was} (deleted)`}</code> on {serverWord(move.from_server)} to <code>{move.to || `${move.to_was} (deleted)`}</code> on {serverWord(move.to_server)}</p>{/if}
	</div>
	<div class="actions"><RefreshButton onclick={() => load()} /></div>
</div>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<ConfirmDialog bind:this={dialog} />

{#if loadError}
	<p class="note" data-testid="move-unknown"><span aria-hidden="true">◌</span> Status unknown: {loadError}{move ? ' What is shown below may be out of date.' : ''}</p>
{/if}
{#if move && words}
	<Card id="state" title="Where it stands" testid="move-state">
		<p><strong tabindex="-1" bind:this={heading}>{words.word}.</strong> {words.text}</p>
		{#if backNote}<p data-testid="back-note">{backNote}</p>{/if}
		{#if move.step}<p data-testid="move-step">{move.step}.</p>{/if}
		{#if move.reason}<p data-testid="move-reason">{move.reason}</p>{/if}
		{#if move.state === 'failed' && move.reason_code !== 'restored' && !copy}
			<!-- What matters most after a failed move: whether the app comes back, and where. -->
			<p data-testid="move-after">
				{move.stopped_at ? `It was stopped for the copy. ServerDock starts it on ${serverWord(move.from_server)} again, once that server is connected.` : 'The move did not stop it.'}
				{#if move.from}<a href="/services/{move.from}">See how {move.from} is now</a>{/if}
			</p>
		{/if}
		<dl class="kv">
			{#if move.stopped_at}<dt>Stopped</dt><dd>{absolute(move.stopped_at)}</dd>{/if}
			{#if downFor(move)}<dt>Was down for</dt><dd>{downFor(move)}</dd>{/if}
			{#if move.bytes}<dt>Data read</dt><dd>{bytes(move.bytes)}</dd>{/if}
			{#if !copy && move.max_down_min}<dt>Gives up after</dt>
				<dd>{move.max_down_min} minutes of outage</dd>{/if}
		</dl>
		{#if follow && move.build && !move.deploy}
			<p><a href="/services/{encodeURIComponent(follow[0])}/{encodeURIComponent(follow[1])}/builds">Follow build #{move.build} of the new app</a></p>
		{/if}
		{#if follow && move.deploy}
			<p><a href={deployPath(follow[0], follow[1], move.deploy)}>Follow deploy #{move.deploy} of the new app</a></p>
		{/if}
		{#if isOpen(move.state)}
			<p><button type="button" onclick={cancel} aria-disabled={busy || cancelling ? 'true' : undefined}>{cancelling ? 'Stopping…' : move.state === 'returning' ? 'Stop going back…' : copy ? 'Stop the copy…' : 'Stop the move…'}</button></p>
			<p class="hint">You can leave this page; the {copy ? 'copy' : 'move'} goes on.</p>
		{/if}
	</Card>
	{#if (move.state === 'switched' || move.state === 'returned') && move.waiting_names?.length}
		<!-- After going back, the traffic went the other way round. -->
		{const went = $derived(serverWord(move.state === 'switched' ? move.to_server : move.from_server))}
		{const left = $derived(serverWord(move.state === 'switched' ? move.from_server : move.to_server))}
		<Card id="waiting" title="Still open: DNS" testid="move-waiting">
			<p>ServerDock has not seen these domains lead to {went} yet:</p>
			<ul>{#each move.waiting_names as n (n)}<li><code>{n}</code></li>{/each}</ul>
			{#if move.waiting_reason}<p data-testid="waiting-reason">{move.waiting_reason}</p>{/if}
			<p>Change each record that you made yourself. ServerDock changes the records it made. Visitors whose DNS still leads to {left} get the maintenance page there once that server is connected; until then the app may still answer there. A name whose record is yours leaves this list after 48 hours, changed or not: check it on the app's Domains page.</p>
			<p>While a record that ServerDock made does not lead to {went}, neither of the two apps can be deleted.</p>
			<p class="hint">ServerDock looks after the move, once a day and when you check a domain. Use Refresh to read this again.</p>
		</Card>
	{/if}
	{#if move.state === 'switched' && move.mode === 'move' && move.from}
		{#key move.id}<GoBack move={move.id} service={move.from} started={wentBack} />{/key}
	{/if}
{:else if !loadError}
	<p class="note">Loading…</p>
{/if}

<style>
	code {
		overflow-wrap: anywhere;
	}
</style>
