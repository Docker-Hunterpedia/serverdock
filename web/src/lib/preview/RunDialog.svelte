<script lang="ts" module>
	export type Job = {
		title: string;
		steps: string[];
		/** What is true afterwards, in one sentence each. */
		done: string;
		failed: string;
		onDone?: () => void;
		onFail?: () => void;
	};
</script>

<script lang="ts">
	// Runs a mock job: its steps advance on a timer, then it says what happened. It cannot be closed while it runs.
	import { onDestroy, tick } from 'svelte';
	import Dialog from '../Dialog.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import Steps from './Steps.svelte';
	import { preview } from './flags.svelte';

	let dialog: Dialog | undefined = $state();
	let job: Job | undefined = $state();
	let at = $state(0);
	let result: 'running' | 'done' | 'failed' = $state('running');
	let timer: ReturnType<typeof setTimeout> | undefined;
	let closeButton: HTMLButtonElement | undefined = $state();

	export function run(j: Job) {
		clearTimeout(timer);
		job = j;
		at = 0;
		result = 'running';
		dialog?.open();
		timer = setTimeout(next, 900);
	}
	async function next() {
		const j = job!;
		const failAt = preview.fail ? Math.max(0, j.steps.length - 2) : -1;
		if (at === failAt) {
			result = 'failed';
			j.onFail?.();
		} else if (++at >= j.steps.length) {
			result = 'done';
			j.onDone?.();
		} else {
			timer = setTimeout(next, 900);
			return;
		}
		await tick();
		closeButton?.focus();
	}
	onDestroy(() => clearTimeout(timer));
</script>

<Dialog bind:this={dialog} title={job?.title ?? ''} dismissable={result !== 'running'} headingFirst>
	{#if job}
		<Steps steps={job.steps} {at} failed={result === 'failed'} />
		<div role="status">
			{#if result === 'done'}<p class="res"><StatusIcon name="ok" /> <span>{job.done}</span></p>
			{:else if result === 'failed'}<p class="res"><StatusIcon name="error" /> <span>{job.failed}</span></p>
			{:else}<p class="note">{job.steps[at]}…</p>{/if}
		</div>
		<div class="actions">
			<button type="button" bind:this={closeButton} aria-disabled={result === 'running' ? 'true' : undefined} onclick={() => result !== 'running' && dialog?.close()}>Close</button>
		</div>
	{/if}
</Dialog>

<style>
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.actions {
		justify-content: flex-end;
	}
</style>
