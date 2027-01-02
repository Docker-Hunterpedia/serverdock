<script lang="ts">
	import { screen } from '../../../lib/screen.svelte';
	import Line from '../../../lib/Line.svelte';
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	// The moves of apps (plan 0046): where each stands, newest first. Read when it is opened and
	// on Refresh.
	import { onDestroy, onMount } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import { listMoves, movePath, serverWord, stateWords, type ListedMove } from '../../../lib/moves';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import { loadErrorMessage } from '../../../lib/services';
	import { absolute } from '../../../lib/time';

	let moves: ListedMove[] | undefined = $state();
	let loadError = $state('');
	let readAt: Date | undefined = $state();
	let status = $state('');
	const ctrl = new AbortController();
	onDestroy(() => ctrl.abort());

	/** Counts the reads: an answer to an older one is dropped. */
	let read = 0;
	async function load(asked = false) {
		const mine = ++read;
		status = asked ? 'Reading…' : '';
		try {
			const out = (await listMoves(ctrl.signal)).moves;
			if (mine !== read) return;
			moves = out;
			readAt = new Date();
			loadError = '';
			if (asked) status = 'Read again.';
		} catch (e) {
			if (mine !== read) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			loadError = msg;
			status = `Status unknown: ${msg}`;
		}
	}
	onMount(() => void load());

	const appName = (now: string, was: string) => now || `${was} (deleted)`;
</script>

<svelte:head>
	<title>Moves · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<PageHeading>Moves of apps</PageHeading>
		<p class="sub"><a href="/servers">Back to Servers</a>{#if readAt}{' '}· Read at {absolute(readAt)}{/if}</p>
	</div>
	<div class="actions"><RefreshButton onclick={() => load(true)} /></div>
</div>

<Alerts error={null} links={[]} {status} />

{#if loadError}
	<p class="note" data-testid="moves-unknown"><span aria-hidden="true">◌</span> Status unknown: {loadError}{moves ? ' What is shown below may be out of date.' : ''}</p>
{/if}
{#if moves === undefined}
	{#if !loadError}<p class="note">Loading…</p>{/if}
{:else if moves.length === 0}
	<p class="note">No app has been moved yet. A move is started on an app's page, in the card Another server. The card shows once another server is connected.</p>
{:else}
	<Card id="moves" title="Newest first" testid="moves-list">
		{#if moves.length >= 50}<p>Only the 50 newest moves are shown.</p>{/if}
		<ul role="list">
			{#each moves as m (m.id)}
				{#if !screen.wide}
					<li>
						<Line facts={[`${serverWord(m.from_server)} to ${serverWord(m.to_server)}`, `started ${absolute(m.created_at)}`]}>
							{#snippet name()}<a href={movePath(m.id)}>{m.mode === 'copy' ? 'Copy' : 'Move'} #{m.id}: {appName(m.from, m.from_was)} to {appName(m.to, m.to_was)}</a>{/snippet}
							{#snippet badge()}<span>{stateWords(m).word}</span>{/snippet}
							{#snippet note()}{#if m.step}<p>{m.step}.</p>{/if}{#if m.reason}<p>{m.reason}</p>{/if}{/snippet}
						</Line>
					</li>
				{:else}
				<li>
					<a class="line" href={movePath(m.id)}>{m.mode === 'copy' ? 'Copy' : 'Move'} #{m.id}: {appName(m.from, m.from_was)} to {appName(m.to, m.to_was)}</a>
					<p><strong>{stateWords(m).word}.</strong> {serverWord(m.from_server)} to {serverWord(m.to_server)}, started {absolute(m.created_at)}.</p>
					{#if m.step}<p>{m.step}.</p>{/if}
					{#if m.reason}<p>{m.reason}</p>{/if}
				</li>
				{/if}
			{/each}
		</ul>
	</Card>
{/if}

<style>
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	li {
		padding: 0.5rem 0;
		border-top: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	li p {
		margin: 0;
	}
	.line {
		display: flex;
		align-items: center;
		min-height: var(--target);
	}
	@media (max-width: 56.24rem) {
		li {
			padding: 0.875rem 0;
		}
		li:first-child {
			border-top: 0;
			padding-top: 0;
		}
	}
</style>
