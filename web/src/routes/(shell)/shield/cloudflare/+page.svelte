<script lang="ts">
	// ShieldDock > Cloudflare lookups (plan 0040, F and G): up to 8 zones, each with a read-only
	// analytics token of its own, which is never shown again, and one question at a time.
	import { onDestroy, onMount, tick } from 'svelte';
	import { runAction } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import Card from '../../../../lib/Card.svelte';
	import CfLookup from '../../../../lib/CfLookup.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import { focusStatus, guardChange } from '../../../../lib/guard';
	import { absolute } from '../../../../lib/time';

	type List = components['schemas']['CfAnalyticsListOutput'];
	type Zone = List['zones'][number];

	let shell: GuardShell | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let list: List | undefined = $state();
	let failed = $state(false);
	let label = $state('');
	let zoneID = $state('');
	let token = $state('');
	let kind = $state('ray');
	let value = $state('');
	let busy = $state(false);
	/** A submit found fields empty. */
	let tried = $state(false);
	const need = (v: string, what: string) => (tried && !v.trim() ? `Give ${what}.` : undefined);
	let ctrl: AbortController | undefined;

	async function load(announce = false): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const r = await runAction<List>('cf_analytics.list', {}, c.signal);
			if (c !== ctrl) return false;
			list = r;
			failed = false;
			if (announce) await shell?.say('Updated.');
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			failed = true;
			await shell?.fail(e, 'Could not read the zones.');
			return false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	async function add(e: Event) {
		e.preventDefault();
		if (busy) return;
		const empty = [
			{ v: label, id: 'zone-label', text: 'Label' },
			{ v: zoneID, id: 'zone-id', text: 'Zone ID' },
			{ v: token, id: 'zone-token', text: 'API token' }
		].filter((f) => !f.v.trim());
		tried = empty.length > 0;
		if (tried) return shell!.alert('Give a label, the zone ID and the token.', empty);
		busy = true;
		await shell?.say('Checking the token with Cloudflare…');
		try {
			await guardChange('cf_analytics.zone_set', { label, zone_id: zoneID, token }, 'to store a Cloudflare token', 'Save');
			const added = label;
			label = zoneID = token = '';
			await load();
			await shell?.say(`Saved the zone ${added}.`);
			await focusStatus();
		} catch (err) {
			await load();
			await shell?.fail(err, 'The zone was not saved.', 'the list shows what is saved');
		} finally {
			busy = false;
		}
	}
	async function remove(z: Zone) {
		const ok = await confirmDialog?.ask({ title: `Forget the zone ${z.label}?`, lines: ['The zone and its token are deleted here. The token stays valid at Cloudflare until you delete it there.'], confirm: 'Forget zone', danger: true });
		if (!ok) return;
		try {
			await guardChange('cf_analytics.zone_remove', { id: z.id }, 'to forget a zone');
			await load();
			await shell?.say(`Forgot the zone ${z.label}.`);
		} catch (e) {
			await load();
			await shell?.fail(e, 'The zone was not removed.', 'the list shows what is saved');
		}
		await tick();
		document.getElementById('zones-title')?.focus();
	}
</script>

<svelte:head><title>Cloudflare lookups · ShieldDock · ServerDock</title></svelte:head>

<ConfirmDialog bind:this={confirmDialog} />

<GuardShell bind:this={shell} title="Cloudflare lookups" sub="Ask Cloudflare what its security products did with a request. Built from Cloudflare's documentation and not yet tried against a real account." onrefresh={() => load(true)}>
	{#if !list}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else}
		<div class="duo">
			<Card id="zones" title="Zones" subpage testid="zones">
				{#if failed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load again. What is shown may be out of date.</p>{/if}
				{#if !list.zones.length}<p>No zone is set up.</p>{/if}
				<ul class="rows act" role="list">
					{#each list.zones as z (z.id)}
						<li>
							<span class="long"><strong>{z.label}</strong> <code>{z.zone_id}</code>
								<span class="small">{z.has_token ? 'A token is stored.' : 'No token stored: set the zone again.'} Last used {absolute(z.last_used_at)}.{z.limits ? (z.limits.enabled ? '' : ' Security events are not available for this zone.') : ''}{z.last_error ? ` Last error: ${z.last_error}` : ''}</span>
							</span>
							<button type="button" onclick={() => remove(z)}>Forget<span class="sr"> {z.label}</span></button>
						</li>
					{/each}
				</ul>
				{#if list.zones.length < list.max}
					<form onsubmit={add} novalidate>
						<h3>Add a zone, or set its token again</h3>
						<Field id="zone-label" label="Label" bind:value={label} error={need(label, 'a label')} maxlength={64} autocomplete="off" />
						<Field id="zone-id" label="Zone ID" bind:value={zoneID} error={need(zoneID, 'the zone ID')} maxlength={32} autocomplete="off" hint="32 characters, on the zone's overview page at Cloudflare." />
						<Field id="zone-token" label="API token" type="password" bind:value={token} error={need(token, 'the token')} autocomplete="off" hint={list.token_note} />
						<p class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Save zone</button></p>
					</form>
				{:else}<p>That is the most zones ({list.max}).</p>{/if}
			</Card>

			{#if list.zones.length}
				<Card id="lookup" title="Look up">
					<div class="field">
						<label for="look-kind">What to ask about</label>
						<select id="look-kind" bind:value={kind}>
							<option value="ray">A Ray ID</option>
							<option value="address">A visitor address</option>
							<option value="blocked">What was blocked for a domain</option>
						</select>
					</div>
					<Field id="look-value" label={kind === 'ray' ? 'Ray ID' : kind === 'address' ? 'Address' : 'Domain'} bind:value autocomplete="off" />
					<CfLookup zones={list.zones} {kind} {value} />
				</Card>
			{/if}
		</div>
	{/if}
</GuardShell>

<style>
	h3 {
		margin: 1rem 0 0.5rem;
		font-size: 1rem;
	}
	.long {
		overflow-wrap: anywhere;
		min-width: 0;
	}
</style>
