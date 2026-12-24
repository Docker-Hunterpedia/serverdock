<script lang="ts">
	// "Under attack" (plan 0040, D): one button with an end. Starting asks nothing; ending early is
	// weaker protection, so the server asks for a fresh code.
	import { ApiError, Cancelled, unknownOutcome } from './api';
	import { CHECK_SENTENCE, OFF_SENTENCE, guardChange, lost } from './guard';
	import { absolute } from './time';
	import { tick } from 'svelte';

	type Props = { service: string; until?: string; domains?: number; off?: boolean; canEdit: boolean; onsaved: (message: string) => Promise<void>; onfail: (message: string) => void };
	let { service, until, domains, off, canEdit, onsaved, onfail }: Props = $props();
	let hours = $state('1');
	let busy = $state(false);
	const id = $props.id();

	async function set(h: number) {
		if (busy) return;
		busy = true;
		try {
			const out = await guardChange<{ notice?: string }>('guard.attack_set', { service, hours: h }, h ? `to switch on Under attack for ${service}` : `to end Under attack for ${service}`, h ? 'Switch on' : 'End it');
			const done = h ? `Under attack was saved for ${service}.` : `The end of Under attack was saved for ${service}.`;
			await onsaved(out.notice ? `${done} ${out.notice}` : done);
		} catch (e) {
			if (e instanceof Cancelled) await onsaved('Cancelled. Nothing was changed.');
			else if (!(e instanceof ApiError)) throw e;
			else if (lost(e)) {
				await onsaved('');
				onfail(unknownOutcome('look at the state shown before pressing again'));
			} else onfail(e.message);
		} finally {
			busy = false;
			await tick();
			document.getElementById(`${id}-btn`)?.focus();
		}
	}
</script>

{#if until}
	<p data-testid="attack-state"><span aria-hidden="true">◆</span> <strong>Under attack</strong> until {absolute(until)} for {service}.</p>
{:else}
	<p data-testid="attack-state">Under attack is off for {service}.</p>
{/if}
{#if canEdit}
	<div class="row">
		{#if until}
			<button type="button" id="{id}-btn" onclick={() => set(0)} aria-disabled={busy ? 'true' : undefined}>End Under attack</button>
		{:else}
			<label for="{id}-hours">Hours</label>
			<select id="{id}-hours" bind:value={hours}>
				{#each ['1', '3', '6', '12', '24'] as h (h)}<option value={h}>{h}</option>{/each}
			</select>
			<button type="button" id="{id}-btn" onclick={() => set(Number(hours))} aria-disabled={busy ? 'true' : undefined}>Switch on Under attack</button>
		{/if}
	</div>
{/if}
{#if off && !until}<p class="unknown-note">{OFF_SENTENCE} Switching on Under attack switches the rest of it on again too.</p>{/if}
<p class="small">
	While it is on: a browser check for every page view, the default limits for everyone and 60 requests a minute without a pass.
	{#if domains === 0}This app has only a public port, so it gets the strict limits and no check.{:else if domains}The public port of this app answers 403 meanwhile.{/if}
	{CHECK_SENTENCE} A pass from before an attack works again afterwards.
</p>

<style>
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
	}
	select {
		min-height: var(--target);
		padding: 0.25rem 0.5rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
</style>
