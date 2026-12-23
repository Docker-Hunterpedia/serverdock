<script lang="ts">
	// One question to Cloudflare about its security events (plan 0040, F). Only when a person presses
	// the button; the answer is sampled and always a list.
	import { tick } from 'svelte';
	import { ApiError, UNREACHABLE, giveUpAfter, runAction } from './api';
	import type { components } from './api-types';
	import Cut from './Cut.svelte';
	import { absolute } from './time';

	type S = components['schemas'];
	type Zone = S['CfAnalyticsListOutput']['zones'][number];
	type Props = { zones: Zone[]; kind: string; value: string; from?: string; to?: string; requestLog?: string };
	let { zones, kind, value, from, to, requestLog }: Props = $props();

	let zone = $state('');
	let out: S['CfAnalyticsLookupOutput'] | undefined = $state();
	let error = $state('');
	let busy = $state(false);
	const id = $props.id();

	$effect(() => {
		void [kind, value, from, to];
		out = undefined;
		error = '';
	});

	async function ask() {
		if (busy) return;
		busy = true;
		error = '';
		out = undefined;
		try {
			const z = Number(zone || zones[0].id);
			out = await runAction<S['CfAnalyticsLookupOutput']>('cf_analytics.lookup', { zone: z, kind, value: value.trim(), from, to }, giveUpAfter(30_000));
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			error = e.code === 'network' ? UNREACHABLE : e.message;
		} finally {
			busy = false;
			await tick();
			document.getElementById(`${id}-result`)?.focus();
		}
	}
</script>

<div class="field">
	<label for="{id}-zone">Cloudflare zone</label>
	<select id="{id}-zone" bind:value={zone}>
		{#each zones as z (z.id)}<option value={String(z.id)}>{z.label}</option>{/each}
	</select>
</div>
<p class="actions"><button type="button" onclick={ask} aria-disabled={busy ? 'true' : undefined}>Ask Cloudflare</button></p>
<div role="status" id="{id}-result" tabindex="-1" data-testid="cf-result">
	{#if busy}<p>Asking Cloudflare…</p>{/if}
	{#if error}<p class="error">{error}</p>{/if}
	{#if out}
		<p>{out.events.length} {out.events.length === 1 ? 'event' : 'events'}, from {absolute(out.from)} to {absolute(out.to)}. {out.sampled} {out.scope}</p>
		{#if out.cut}<p class="unknown-note">The time range was cut to what this zone allows: from {absolute(out.from)} to {absolute(out.to)}.</p>{/if}
		{#if out.more}<p>There are more events than shown.</p>{/if}
		{#if out.empty}<p>{out.empty}{#if requestLog}{' '}<a href={requestLog}>Search the request log</a>.{/if}</p>{/if}
		<ul class="events" role="list">
			{#each out.events as ev, i (i)}
				<li>
					{absolute(ev.time)}: <strong>{ev.action}</strong> by {ev.source}{ev.rule_id ? ` (rule ${ev.rule_id})` : ''}<br />
					{ev.method ?? ''} <bdi>{ev.host}</bdi> <Cut text={ev.path} what="path" /><br />
					<bdi>{ev.address}</bdi> {ev.country} {ev.asn}{ev.ray ? `, Ray ID ${ev.ray}` : ''}<br />
					<Cut text={ev.user_agent} what="user agent" />
				</li>
			{/each}
		</ul>
	{/if}
</div>

<style>
	.events {
		padding: 0;
		list-style: none;
	}
	.events li {
		margin: 0 0 0.75rem;
		overflow-wrap: anywhere;
	}
</style>
