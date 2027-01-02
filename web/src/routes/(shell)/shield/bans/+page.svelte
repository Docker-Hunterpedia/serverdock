<script lang="ts">
	import Badge from '../../../../lib/Badge.svelte';
	import Line from '../../../../lib/Line.svelte';
	// ShieldDock > Bans (plan 0040, C and G): the active bans and slowed addresses of one server, with
	// Unban, View requests and the suggestion to block a range. Read when opened and by Refresh.
	import { visible } from '../../../../lib/labels';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import ServerSwitcher from '../../../../lib/ServerSwitcher.svelte';
	import { screen } from '../../../../lib/screen.svelte';
	import { onDestroy, tick, untrack } from 'svelte';
	import { runAction, giveUpAfter } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import GuardRules from '../../../../lib/GuardRules.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { banReason, neutralName, focusStatus, getGuard, guardChange, viewRequestsOf, type Guard } from '../../../../lib/guard';
	import { absolute } from '../../../../lib/time';

	type S = components['schemas'];
	type Out = S['GuardBansOutput'];
	type Ban = Out['bans'][number];

	let shell: GuardShell | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let rules: GuardRules | undefined = $state();
	let blocking: { service: string; guard: Guard } | undefined = $state();
	const server = $derived(page.url.searchParams.get('server') ?? '');
	let out: Out | undefined = $state();
	let bans: Ban[] = $state([]);
	let failed = $state(false);
	let ctrl: AbortController | undefined;

	async function load(announce = false, cursor?: string): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		if (!cursor) {
			out = undefined;
			bans = [];
		}
		try {
			const o = await runAction<Out>('guard.bans', { server, cursor }, AbortSignal.any([c.signal, giveUpAfter(20_000)]));
			if (c !== ctrl) return false;
			out = o;
			bans = cursor ? [...bans, ...o.bans] : o.bans;
			failed = false;
			if (announce) await shell?.say(`${bans.length} ${bans.length === 1 ? 'ban' : 'bans'} shown.`);
			if (cursor && !o.next) await focusStatus();
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			failed = true;
			await shell?.fail(e, 'Could not read the bans.');
			return false;
		}
	}
	// Read when opened, and again when the switcher chooses another server.
	let read = false;
	$effect(() => {
		void server;
		untrack(() => void load(read));
		read = true;
	});
	onDestroy(() => ctrl?.abort());

	const scope = (b: Ban) => (!b.domain ? 'The whole app' : b.domain.startsWith(':') ? `Port ${b.domain.slice(1)}` : b.domain);

	async function unban(b: Ban) {
		const ok = await confirmDialog?.ask({ title: `Unban ${visible(b.address)}?`, lines: [`${b.service}, ${scope(b)}. ${banReason(b.reason)}, until ${absolute(b.until)}.`, 'It can be banned again for new strikes.'], confirm: 'Unban' });
		if (!ok) return;
		try {
			await guardChange('guard.unban', { service: b.service, domain: b.domain, address: b.address });
			const again = await load();
			await shell?.say(again ? `The server took the request to unban ${b.address}. The list shows what it has now.` : `The server took the request to unban ${b.address}. The list could not be read again.`);
			await tick();
			document.getElementById('bans-title')?.focus();
		} catch (e) {
			await shell?.fail(e, 'The ban was not removed.', 'use Refresh to see whether it is still listed');
		}
	}

	async function block(service: string, range: string) {
		try {
			blocking = { service, guard: await getGuard(service) };
			await tick();
			rules?.openNew({ name: neutralName('Blocked range'), cidrs: range }, 24);
		} catch (e) {
			await shell?.fail(e, `Could not load the rules of ${service}.`);
		}
	}

	async function view(b: Ban) {
		viewRequestsOf(b.address);
		await goto(`/services/${b.service.split('/').map(encodeURIComponent).join('/')}/requests`);
	}

	const columns = [
		{ key: 'address', label: 'Address' },
		{ key: 'app', label: 'App and scope', phone: 'detail' },
		{ key: 'why', label: 'Reason', phone: 'row' },
		{ key: 'since', label: 'Since and until', phone: 'row' },
		{ key: 'still', label: 'Still trying', phone: 'row' },
		{ key: 'do', label: 'Actions', phone: 'actions' }
	];
</script>

<svelte:head><title>Bans · ShieldDock · ServerDock</title></svelte:head>

<ConfirmDialog bind:this={confirmDialog} />

<GuardShell bind:this={shell} title="Bans" sub="Kept in each server's memory: a restart or an update forgets them." onrefresh={() => load(true)}>
	<div class="stack">
		{#if !screen.wide}<ServerSwitcher />{/if}
		<Card id="bans" title="Active bans" subpage testid="bans">
			{#if !out}
				<p class="note">{failed ? '◌ Unknown: the bans could not be read. Use Refresh to try again.' : 'Reading the bans…'}</p>
			{:else}
				{#if out.full}<p><strong>The ban table is full.</strong></p>{/if}
				<ResponsiveTable caption="Active bans" hideCaption cardsWhenTight {columns} rows={bans} rowKey={(b: Ban) => `${b.service} ${b.domain ?? ''} ${b.address}`} rowLabel={(b: Ban) => b.address} empty="No address is banned or slowed.">
					{#snippet phone(b: Ban)}
						<Line
							about="{b.address} of {b.service}"
							menu={[{ label: 'Unban', onpick: () => unban(b) }, { label: 'View requests', onpick: () => view(b) }]}
							facts={[`${b.service}, ${visible(scope(b))}`, banReason(b.reason), `${b.strikes} strikes`, b.per_min ? `slowed to ${b.per_min} a minute` : '', `${absolute(b.since)} to ${absolute(b.until)}`, b.hits ? `${b.hits} requests since` : 'no request since']}
						>
							{#snippet name()}<bdi>{visible(b.address)}</bdi>{/snippet}
							{#snippet badge()}{#if b.per_min}<Badge symbol="◐" word="Slowed" />{:else}<Badge icon="error" word="Banned" />{/if}{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(b: Ban, key: string)}
						{#if key === 'address'}<bdi class="long">{visible(b.address)}</bdi>
						{:else if key === 'app'}<span class="long">{b.service}, {visible(scope(b))}</span>
						{:else if key === 'why'}{banReason(b.reason)}, {b.strikes} strikes{b.per_min ? `. Slowed to ${b.per_min} a minute` : ''}
						{:else if key === 'since'}{absolute(b.since)} to {absolute(b.until)}
						{:else if key === 'still'}{b.hits ? `${b.hits} requests` : 'No'}
						{:else}<span class="acts"><button type="button" onclick={() => unban(b)}>Unban<span class="sr"> {b.address} of {b.service}</span></button><button type="button" onclick={() => view(b)}>View requests<span class="sr"> of {b.address}</span></button></span>{/if}
					{/snippet}
				</ResponsiveTable>
				{#if out.next}<p class="actions"><button type="button" onclick={() => load(true, out!.next)}>Show more bans</button></p>{/if}
			{/if}
			<p class="small">Visitors through Cloudflare are slowed, never refused. Addresses are personal data.</p>
		</Card>

		{#if out?.ranges.length}
			<Card id="ranges" title="Block this range?">
				<ul class="rows" role="list">
					{#each out.ranges as r (`${r.service} ${r.range}`)}
						<li>
							<span><bdi>{visible(r.range)}</bdi>: {r.bans} bans in {r.service}{r.search_engine ? '. A search engine is among them.' : ''}</span>
							<button type="button" onclick={() => block(r.service, r.range)}>Block…<span class="sr"> {r.range}</span></button>
						</li>
					{/each}
				</ul>
			</Card>
		{/if}
		{#if blocking}
			<GuardRules bind:this={rules} service={blocking.service} guard={blocking.guard} canEdit listed={false} reload={async () => void (blocking = { service: blocking!.service, guard: await getGuard(blocking!.service) })} onsaved={(m) => shell?.say(m)} onfail={(m) => void shell?.alert(m)} />
		{/if}
	</div>
</GuardShell>

<style>
	.long {
		overflow-wrap: anywhere;
	}
</style>
