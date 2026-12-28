<script lang="ts">
	// What one run of a command printed (plan 0037): read when it is opened, shown as plain text, forgotten when it is closed.
	import { runAction, ApiError } from './api';
	import Dialog from './Dialog.svelte';
	import Mark from './Mark.svelte';
	import { mutationMessage } from './services';
	import { runMark, took, type TaskOutput, type TaskRun } from './tasks';
	import { absolute } from './time';

	let dialog: Dialog | undefined = $state();
	let title = $state('');
	let out: TaskOutput | undefined = $state();
	let error = $state('');
	let seq = 0;

	export async function show(service: string, run: TaskRun, name: string) {
		const mine = ++seq;
		[title, out, error] = [`Output of ${name}`, undefined, ''];
		dialog?.open();
		try {
			const r = await runAction<TaskOutput>('services.command_output', { service, run: run.id });
			if (mine === seq) out = r;
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (mine === seq) error = mutationMessage(e);
		}
	}
	function forget() {
		seq++;
		out = undefined;
	}
</script>

<Dialog bind:this={dialog} {title} wide onclose={forget}>
	{#if out}
		{const m = $derived(runMark(out.run))}
		<p><Mark symbol={m.symbol} icon={m.icon} /> {m.word}{typeof out.run.exit_code === 'number' ? `, exit code ${out.run.exit_code}` : ''} · {absolute(out.run.started_at)}{took(out.run) && ` · took ${took(out.run)}`}</p>
		{#if out.run.reason}<p>{out.run.reason}</p>{/if}
		{#if out.cut}<p class="hint">Only the end is kept.</p>{/if}
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log must be reachable by keyboard: plan 0004 accessibility rules) -->
		<pre tabindex="0" role="group" aria-label={title} data-testid="run-output">{out.text || '(it printed nothing)'}</pre>
		<p class="hint">The app's saved secrets were removed. Other private data may still be in it.</p>
	{:else}
		<p role="status">{error || 'Loading the output…'}</p>
	{/if}
	<div class="actions"><button type="button" onclick={() => dialog?.close()}>Close</button></div>
</Dialog>

<style>
	pre {
		margin: 0 0 0.75rem;
		padding: 0.875rem 1rem;
		max-height: 24rem;
		overflow: auto;
		font: 0.8125rem/1.65 var(--mono);
		background: var(--code-bg);
		color: var(--code-text);
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		overflow-wrap: normal;
	}
</style>
