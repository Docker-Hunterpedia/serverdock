<script lang="ts">
	// How one protection stands, as its server confirmed it (plan 0040, A: never "on" before that).
	import { stateMark, type Status } from './guard';
	import { absolute } from './time';

	let { status, server, testid = 'guard-state' }: { status: Status; server?: string; testid?: string } = $props();
	const mark = $derived(stateMark(status.state));
</script>

<div data-testid={testid} data-state={status.state}>
	<p class="state"><span aria-hidden="true">{mark.symbol}</span> <strong>{mark.word}</strong>{status.reason ? `: ${status.reason}` : ''}</p>
	{#if status.closed}<p><strong>The app is closed to visitors</strong> until its protection is in force.</p>{/if}
	{#if status.unsupported}<p>The agent of {server || 'this server'} cannot protect apps: update it.</p>{/if}
	{#if status.confirmed_at}<p class="small">{server || 'This server'} last confirmed the protection at {absolute(status.confirmed_at)}.</p>{/if}
</div>

<style>
	.state {
		margin: 0 0 0.375rem;
		overflow-wrap: anywhere;
	}
</style>
