<script lang="ts">
	// Who tried a port lately (ports.activity): read when asked for, kept by the server in memory only.
	import { ApiError, runAction } from './api';
	import type { components } from './api-types';
	import { absolute } from './time';
	let { service, proto, port }: { service: string; proto: string; port: number } = $props();

	const WORDS: Record<string, string> = { accepted: 'let in', address: 'refused: address not allowed', rate: 'refused: too many new connections', limit: 'refused: too many at once', handshake: 'refused: no TLS', dial: 'the app did not answer' };
	let shown = $state(false);
	let data: components['schemas']['PortsActivityOutput'] | undefined = $state();
	let failed = $state('');
	async function toggle() {
		shown = !shown;
		if (!shown) return;
		data = undefined;
		failed = '';
		try {
			data = await runAction<components['schemas']['PortsActivityOutput']>('ports.activity', { service, proto, public_port: port });
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			failed = e.message;
		}
	}
</script>

<button type="button" aria-expanded={shown} onclick={toggle}>Activity<span class="sr"> of {proto.toUpperCase()} {port}</span></button>
<!-- The status region is always there and holds only the summary: the lines are read when the person goes to them. -->
<div class="activity" role="status">
	{#if shown}
		{#if failed}<p class="small">{failed}</p>
		{:else if !data}<p class="small">Reading…</p>
		{:else}
			<p class="small">{data.active} connected now.{#each Object.entries(data.counts) as [r, n] (r)}{' '}{n} {WORDS[r] ?? r}.{/each}{#if !data.last.length}{' '}Nobody has tried since ServerDock started.{/if}</p>
		{/if}
	{/if}
</div>
{#if shown && data?.last.length}
	<ul class="activity small">{#each data.last.slice(-10).reverse() as s, i (i)}<li><bdi>{s.addr}</bdi>, {WORDS[s.result] ?? s.result}, {absolute(s.at)}</li>{/each}</ul>
{/if}

<style>
	.activity {
		flex-basis: 100%;
	}
</style>
