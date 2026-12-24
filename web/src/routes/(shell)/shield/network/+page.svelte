<script lang="ts">
	// ShieldDock > Network data (plan 0040, E and G): the downloaded lists and file, each off until a
	// person switches it on. A download is queued, not done, and missing data never reads as no match.
	import { onDestroy, onMount, tick } from 'svelte';
	import { runAction } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import { DBIP_URL, guardChange } from '../../../../lib/guard';
	import { absolute } from '../../../../lib/time';

	type Item = components['schemas']['NetdataStatusOutput']['items'][number];

	let shell: GuardShell | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let items: Item[] | undefined = $state();
	let failed = $state(false);
	let busy = $state(false);
	let ctrl: AbortController | undefined;

	const NAMES: Record<string, string> = { country: 'Country data', tor: 'Tor exit list', hosting: 'Hosting networks and Bing' };
	const EVERY: Record<string, string> = { country: 'monthly', tor: 'daily', hosting: 'weekly' };
	const STATES: Record<string, string> = { ready: 'Has it', sending: 'Being sent', offline: 'Not connected', agent_old: 'Its agent is too old: update it', unknown: 'Unknown' };

	/** Each card has the same buttons: the list is part of their names. */
	const of = (i: Item) => `(${NAMES[i.kind] ?? i.kind})`;

	async function load(announce = false): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const r = await runAction<{ items: Item[] }>('netdata.status', {}, c.signal);
			if (c !== ctrl) return false;
			items = r.items;
			failed = false;
			if (announce) await shell?.say('Updated.');
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			failed = true;
			await shell?.fail(e, 'Could not read the network data.');
			return false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	async function run(i: Item, change: (why: string) => Promise<unknown>, done: string) {
		if (busy) return;
		busy = true;
		try {
			await change(`to change the ${NAMES[i.kind].toLowerCase()}`);
			await load();
			await shell?.say(done);
		} catch (e) {
			await load();
			await shell?.fail(e, 'Nothing was changed.', 'the page shows what is saved');
		} finally {
			busy = false;
			await tick();
			document.getElementById(`net-${i.kind}-title`)?.focus();
		}
	}
	async function remove(i: Item) {
		const ok = await confirmDialog?.ask({ title: `Delete the ${NAMES[i.kind].toLowerCase()}?`, lines: ['It is deleted here and, by a queued job, on the servers, and its download is switched off.', 'Rules that need it stop matching.'], confirm: 'Delete', danger: true });
		if (ok) await run(i, (why) => guardChange('netdata.remove', { kind: i.kind }, why), 'The removal was queued.');
	}
</script>

<svelte:head><title>Network data · ShieldDock · ServerDock</title></svelte:head>

<ConfirmDialog bind:this={confirmDialog} />

<GuardShell bind:this={shell} title="Network data" sub="Lists that rules use. Nothing is downloaded until you switch it on." onrefresh={() => load(true)}>
	{#if !items}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else}
		<div class="stack">
			{#if failed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load again. What is shown may be out of date.</p>{/if}
			{#each items as i (i.kind)}
				<Card id="net-{i.kind}" title={NAMES[i.kind] ?? i.kind} subpage testid="net-{i.kind}">
					<p>
						{#if !i.present}<strong>Not downloaded.</strong> Rules that need it do not match.
						{:else if i.expired}<strong>Too old to use</strong> (from {absolute(i.fetched_at)}): it is not applied.
						{:else}Downloaded {absolute(i.fetched_at)}{i.list_date ? `, list of ${i.list_date}` : ''}{i.entries ? `, ${i.entries} entries` : ''}.{/if}
						{#if i.pending}{' '}A download is queued.{/if}
					</p>
					{#if i.error}<p class="error">{i.error}</p>{/if}
					<p class="small">From <a href={i.source.url || undefined} target="_blank" rel="noopener noreferrer">{i.source.name}</a>{i.source.licence ? `, ${i.source.licence}` : ''}.{#if i.kind === 'country'}{' '}Country data by <a href={DBIP_URL} target="_blank" rel="noopener noreferrer">DB-IP.com</a>.{/if}</p>
					{#if i.parts}
						<ul>{#each i.parts as p (p.name)}<li>{p.name}: {p.error ? `failed: ${p.error}` : p.fetched_at ? `${p.entries ?? 0} entries, ${absolute(p.fetched_at)}` : 'not downloaded'}</li>{/each}</ul>
					{/if}
					{#if i.not_included?.length}<p class="small">Not included: {i.not_included.join(', ')}.</p>{/if}
					{#if i.refused}
						<div class="unknown-note" data-testid="refused-list">
							<p>A new list of {i.refused.entries} entries from {absolute(i.refused.fetched_at)} was refused because it is much shorter than the one before.</p>
							<button type="button" onclick={() => run(i, (why) => guardChange('netdata.tor_accept', { sha256: i.refused!.sha256 }, why), 'Accepted the shorter list.')}>Accept the shorter list<span class="sr"> {of(i)}</span></button>
						</div>
					{/if}
					{#if i.servers.length}
						<ul aria-label="Servers">
							{#each i.servers as s (s.server)}<li>{s.server || 'This server'}: {STATES[s.state] ?? s.state}{s.state === 'sending' && s.size ? ` (${Math.floor(((s.have ?? 0) * 100) / s.size)} %)` : ''}</li>{/each}
						</ul>
					{/if}
					<p class="small">{i.auto ? `Updates by itself, ${EVERY[i.kind]}.` : 'Does not update by itself.'}</p>
					<p class="acts">
						<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => run(i, (why) => guardChange('netdata.set', { kind: i.kind, auto: !i.auto }, why), i.auto ? 'Automatic download switched off.' : 'Automatic download switched on; a download was queued.')}>{i.auto ? 'Switch automatic download off' : `Download ${EVERY[i.kind]}`}<span class="sr"> {of(i)}</span></button>
						<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => run(i, (why) => guardChange('netdata.refresh', { kind: i.kind }, why), 'A download was queued, not done yet. Use Refresh to see how it went.')}>Download now<span class="sr"> {of(i)}</span></button>
						{#if i.present}<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => remove(i)}>Delete<span class="sr"> {of(i)}</span></button>{/if}
					</p>
				</Card>
			{/each}
		</div>
	{/if}
</GuardShell>
