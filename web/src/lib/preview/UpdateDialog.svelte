<script lang="ts">
	// U1: what a newer ServerDock brings, the steps of the update, and what happened.
	import { onDestroy, tick } from 'svelte';
	import Dialog from '../Dialog.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import Steps from './Steps.svelte';
	import { preview } from './flags.svelte';
	import { update } from './update.svelte';

	const STEPS = ['Downloading', 'Checking the signature', 'Backing up', 'Restarting', 'Checking'];
	const NEWS = ['Run every server task with buttons, without SSH.', 'Check the whole server and fix what is wrong.', 'Restore ServerDock from a backup in the dashboard.', 'Failed deploys say why, in plain words.'];

	let dialog: Dialog | undefined = $state();
	let phase: 'ask' | 'running' | 'done' | 'failed' = $state('ask');
	let at = $state(0);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let closeButton: HTMLButtonElement | undefined = $state();

	export function open() {
		if (phase !== 'running') phase = update.available ? 'ask' : 'done';
		dialog?.open();
	}
	function start() {
		phase = 'running';
		at = 0;
		timer = setTimeout(next, 1100);
	}
	async function next() {
		if (preview.fail && at === 3) phase = 'failed';
		else if (++at >= STEPS.length) {
			phase = 'done';
			update.available = false;
		} else {
			timer = setTimeout(next, 1100);
			return;
		}
		await tick();
		closeButton?.focus();
	}
	onDestroy(() => clearTimeout(timer));
	const title = $derived(phase === 'ask' ? 'ServerDock 0.3.0 is ready' : phase === 'running' ? 'Updating to 0.3.0' : phase === 'done' ? 'ServerDock is updated' : 'The update did not start');
</script>

<Dialog bind:this={dialog} {title} dismissable={phase !== 'running'} headingFirst>
	{#if phase === 'ask'}
		<p class="note">You run 0.2.0.</p>
		<ul class="news">{#each NEWS as n (n)}<li>{n}</li>{/each}</ul>
		<p>Your apps keep running. The dashboard is away for about 10 seconds.</p>
		<p>1 server has an older agent. It is updated after this one.</p>
		<p><a href="https://github.com/Docker-Hunterpedia/serverdock/releases" target="_blank" rel="noreferrer">Release notes<span class="sr"> (opens in a new tab)</span></a></p>
		<p class="pv">Preview: example data, nothing runs <button type="button" class="link" aria-pressed={preview.fail} onclick={() => (preview.fail = !preview.fail)}>{preview.fail ? 'Failure is on: show success' : 'Show the failure'}</button></p>
		<div class="actions">
			<button type="button" onclick={() => dialog?.close()}>Later</button>
			<button type="button" class="primary" onclick={start}>Update now</button>
		</div>
	{:else}
		{#if phase !== 'done'}<Steps steps={STEPS} {at} failed={phase === 'failed'} />{/if}
		<div role="status">
			{#if phase === 'done'}<p class="res"><StatusIcon name="ok" /> <span>ServerDock 0.3.0 is running. The agent on web1 is being updated.</span></p>
			{:else if phase === 'failed'}<p class="res"><StatusIcon name="error" /> <span>The update did not start. Version 0.2.0 is back and your apps were not touched.</span></p>
			{:else}<p class="note">Keep this page open; it reconnects by itself.</p>{/if}
		</div>
		<div class="actions">
			<button type="button" bind:this={closeButton} aria-disabled={phase === 'running' ? 'true' : undefined} onclick={() => phase !== 'running' && dialog?.close()}>Close</button>
		</div>
	{/if}
</Dialog>

<style>
	.news {
		margin: 0 0 1rem;
		padding: 0.75rem 1rem 0.75rem 2rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.actions {
		justify-content: flex-end;
	}
	.pv {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		align-items: center;
		gap: 0 1rem;
		margin: 0 0 0.75rem;
		padding: 0 0.75rem;
		border: 1px dashed var(--line-2);
		border-radius: 0.5rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.pv button.link {
		color: var(--muted);
		font-size: 0.8125rem;
	}
</style>
