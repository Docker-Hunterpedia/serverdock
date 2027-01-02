<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	let address: AddressForm | undefined = $state();
	import Card from '../../../../lib/Card.svelte';
	// Settings > DNS (plan 0041, 41-F1): the Cloudflare zones and their tokens, this server's public address, the records
	// that wait to be deleted, and the hold after a restore. A token is typed into one dialog and wiped when it closes: the
	// server never sends one back.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import AddressForm from '../../../../lib/AddressForm.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import RecordResult from '../../../../lib/RecordResult.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { ApiError, giveUpAfter, runAction, signedOutReason, unknownOutcome } from '../../../../lib/api';
	import { dateOnly } from '../../../../lib/certs';
	import { listZones, recordText, RESTRICT_PAGE, sslMode, TOKEN_PAGE, TOKEN_PERMISSIONS, zoneState, type DnsRecord, type RecordResultOut, type Schemas, type Zone, type Zones } from '../../../../lib/dns';
	import { loadErrorMessage, mutationMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';

	let data: Zones | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let tokenDialog: Dialog | undefined = $state();
	let holdDialog: Dialog | undefined = $state();
	let ctrl: AbortController | undefined;

	/** The zone whose token is replaced; absent: a new zone is added. */
	let replacing: string | undefined = $state();
	let zone = $state('');
	let token = $state('');
	let dlgError = $state('');
	/** An empty field of the token dialog, tied to that field. */
	let zoneErr = $state('');
	let tokenErr = $state('');
	let zoneEl: HTMLInputElement | undefined = $state();
	let tokenEl: HTMLInputElement | undefined = $state();
	let busy = $state(false);
	/** What the last save said beyond "saved": warnings and the resumed names. */
	let notes: string[] = $state([]);
	let left: DnsRecord[] = $state([]);
	let result: RecordResultOut | undefined = $state();
	let v4 = $state('');
	let v6 = $state('');

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await listZones(c.signal);
			if (c !== ctrl) return;
			data = out;
			error = null;
			if (announce) await say(`Updated. ${out.zones.length} ${out.zones.length === 1 ? 'zone' : 'zones'}.`);
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = msg;
		}
	}
	async function say(t: string) {
		status = '';
		await tick();
		status = t;
	}
	/** A result: said once, and focus goes to it, because the control that asked may be gone. */
	async function done(t: string) {
		error = null;
		await say(t);
		await tick();
		alerts?.focusStatus();
	}
	async function alert(t: string) {
		status = '';
		error = t;
		await tick();
		alerts?.focus();
	}
	/** For an action asked from the page itself (no dialog holds the error). */
	async function fail(e: unknown, check: string) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (e.code !== 'network') return alert(mutationMessage(e));
		await load();
		await alert(unknownOutcome(check));
	}
	/** For an action asked from a dialog: the error stays in it. */
	async function dialogFail(e: unknown, check: string) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		dlgError = e.code === 'network' ? unknownOutcome(check) : mutationMessage(e);
		if (e.code === 'network') await load();
	}

	onMount(() => {
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
	});

	function openToken(z?: string) {
		replacing = z;
		zone = z ?? '';
		token = '';
		dlgError = zoneErr = tokenErr = '';
		tokenDialog?.open();
	}

	async function saveToken(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const name = zone.trim().toLowerCase();
		dlgError = '';
		zoneErr = name ? '' : 'Enter the zone.';
		tokenErr = token.trim() ? '' : 'Enter its token.';
		if (zoneErr || tokenErr) {
			await tick();
			(zoneErr ? zoneEl : tokenEl)?.focus();
			return;
		}
		busy = true;
		dlgError = '';
		notes = [];
		try {
			const out = await runAction<Schemas['DnsZoneSetOutput']>('dns.zone_set', { zone: name, token: token.trim() }, giveUpAfter(60_000));
			tokenDialog?.close();
			notes = [...out.warnings, ...(out.resumed.length ? [`Certificate checks resumed for ${out.resumed.join(', ')}.`] : []), ...(out.notice ? [out.notice] : [])];
			await load();
			await done(`${replacing ? 'The new token of' : 'Added'} ${out.zone.zone}${replacing ? ' is stored' : ''}. Cloudflare accepted it.`);
		} catch (err) {
			await dialogFail(err, 'close this and look at the zones before trying again');
		} finally {
			busy = false;
		}
	}

	async function removeZone(z: Zone) {
		const forget = z.records > 0;
		const ok = await confirm?.ask({
			title: `Remove ${z.zone}?`,
			lines: forget
				? [
						`ServerDock made ${z.records} ${z.records === 1 ? 'record' : 'records'} in this zone. Removing the zone now forgets them: they stay at Cloudflare and you delete them there by hand.`,
						'To have ServerDock delete them instead, cancel and remove their domains first.'
					]
				: ['The stored token is deleted. ServerDock can no longer create or change records in this zone.'],
			confirm: forget ? 'Remove and leave the records' : `Remove ${z.zone}`,
			danger: true
		});
		if (!ok) return say(`Cancelled. ${z.zone} was not removed.`);
		notes = [];
		left = [];
		try {
			const out = await runAction<Schemas['DnsZoneRemoveOutput']>('dns.zone_remove', { zone: z.zone, ...(forget ? { forget_records: true } : {}) }, giveUpAfter(60_000));
			left = out.left;
			await load();
			await done(out.left.length ? `Removed ${out.zone}. ${out.left.length} ${out.left.length === 1 ? 'record stays' : 'records stay'} at Cloudflare: see below.` : `Removed ${out.zone}.`);
		} catch (e) {
			await fail(e, 'look at the zones before trying again');
		}
	}

	function openHold() {
		v4 = data?.address.ipv4 ?? '';
		v6 = data?.address.ipv6 ?? '';
		dlgError = '';
		holdDialog?.open();
	}
	async function confirmMachine(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		dlgError = '';
		try {
			await runAction<Schemas['DnsConfirmMachineOutput']>('dns.confirm_machine', { ipv4: v4.trim(), ipv6: v6.trim() }, giveUpAfter(60_000));
			holdDialog?.close();
			await load();
			await done('This machine replaces the old one. ServerDock changes DNS records again.');
		} catch (err) {
			await dialogFail(err, 'close this and reload the page: the notice is gone if it went through');
		} finally {
			busy = false;
		}
	}

	/** What waits, by name: "Delete now" deletes every waiting record of one. */
	const pending = $derived(
		Object.entries(
			(data?.pending_deletions ?? []).reduce<Record<string, DnsRecord[]>>((all, r) => {
				(all[r.name] ??= []).push(r);
				return all;
			}, {})
		)
	);

	async function deleteNow(name: string, records: DnsRecord[]) {
		if (busy) return;
		const ok = await confirm?.ask({
			title: `Delete the records of ${name} now?`,
			lines: [`ServerDock deletes its waiting records of ${name} at Cloudflare: ${records.map(recordText).join('; ')}. Records it did not make stay.`],
			confirm: 'Delete now',
			danger: true
		});
		if (!ok) return say('Cancelled. Nothing was deleted.');
		busy = true;
		result = undefined;
		await say(`Asking Cloudflare to delete the records of ${name}…`);
		try {
			const out = await runAction<Schemas['DomainsDnsFixOutput']>('domains.dns_fix', { name: name, delete_only: true }, giveUpAfter(60_000));
			result = out.record_result;
			await load();
			const all = out.record_result.done && !out.record_result.left?.length && !out.record_result.kept?.length;
			await done(all ? `Deleted the waiting records of ${name}.` : `Not everything was deleted for ${name}: see below.`);
		} catch (e) {
			await fail(e, 'look at the list before trying again');
		} finally {
			busy = false;
		}
	}
</script>

<SettingsSection section="DNS" description="The Cloudflare zones ServerDock may create records in. It changes only records it made itself." />
<Alerts {error} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirm} />

{#if !data}
	{#if error}<p><button type="button" onclick={() => load(true)}>Try again</button></p>{:else}<p class="note">Loading the zones…</p>{/if}
{:else}
	{#if data.hold}
		<section class="banner" aria-labelledby="hold-h" data-testid="dns-hold">
			<h2 id="hold-h"><StatusIcon name="warn" /> Restored from a backup</h2>
			<p>This panel was restored from a backup. If the old machine still runs, both would change the same DNS records.</p>
			<p>Until you confirm, ServerDock changes nothing at Cloudflare.</p>
			<button type="button" class="primary" onclick={openHold}>This machine replaces the old one</button>
		</section>
	{/if}

	{#if notes.length}
		<ul class="notes" data-testid="zone-notes">{#each notes as n (n)}<li><StatusIcon name="info" /> {n}</li>{/each}</ul>
	{/if}
	{#if left.length}
		<div class="notes" data-testid="zone-left">
			<p>Delete these records in Cloudflare by hand:</p>
			<ul>{#each left as r (r.type + r.name + r.content)}<li>{recordText(r)}</li>{/each}</ul>
		</div>
	{/if}
	{#if result && (result.left?.length || result.kept?.length || !result.done)}<RecordResult {result} />{/if}

	<Card id="zones" title="Zones">
		{#snippet actions()}
			<button type="button" class="primary" onclick={() => openToken()}>Add zone</button>
		{/snippet}
		<p class="note">A zone is a domain you keep at Cloudflare, such as example.com. A record is one entry in its DNS that says which address a name goes to. A proxied record sends visitors through Cloudflare first, so they do not see the server's address.</p>
		<ResponsiveTable
			caption="Cloudflare zones"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'zone', label: 'Zone' },
				{ key: 'state', label: 'State', phone: 'state' },
				{ key: 'token', label: 'Token', phone: 'row' },
				{ key: 'ssl', label: 'SSL mode', phone: 'row' },
				{ key: 'records', label: 'Records', phone: 'row' },
				{ key: 'actions', label: 'Actions', phone: 'actions' }
			]}
			rows={data.zones}
			rowKey={(z) => z.zone}
			rowLabel={(z) => z.zone}
			empty="No zone yet. Add one to have ServerDock create the DNS records of your domains."
		>
			{#snippet phone(z)}
				<Line
					about="for {z.zone}"
					menu={[{ label: 'Replace token', onpick: () => openToken(z.zone) }, { label: 'Remove', danger: true, onpick: () => removeZone(z) }]}
					facts={[z.token_set ? `token stored${z.token_hint ? `, ends in ${z.token_hint}` : ''}` : 'token not stored', z.token_expires_at ? `valid until ${dateOnly(z.token_expires_at)}` : 'no end date, or not known', `${sslMode(z.ssl_mode)}${z.ssl_mode && z.checked_at ? ` (read ${absolute(z.checked_at)})` : ''}`, `${z.records} ${z.records === 1 ? 'record' : 'records'}`, z.dns01_domains.length ? `DNS-01 for ${z.dns01_domains.join(', ')}` : '']}
				>
					{#snippet name()}{z.zone}{/snippet}
					{#snippet badge()}<span><StatusIcon name={z.state === 'ok' ? 'ok' : 'warn'} /> {zoneState(z.state)}</span>{/snippet}
					{#snippet note()}{#if z.state_detail}{z.state_detail}{/if}{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(z, key)}
				{#if key === 'zone'}{z.zone}
				{:else if key === 'state'}<StatusIcon name={z.state === 'ok' ? 'ok' : 'warn'} /> {zoneState(z.state)}{#if z.state_detail}<span class="sl">{z.state_detail}</span>{/if}
				{:else if key === 'token'}{z.token_set ? `Stored${z.token_hint ? `, ends in ${z.token_hint}` : ''}` : 'Not stored'}<span class="sl">{z.token_expires_at ? `Valid until ${dateOnly(z.token_expires_at)}` : 'No end date, or not known'}</span>
				{:else if key === 'ssl'}{sslMode(z.ssl_mode)}{#if z.ssl_mode && z.checked_at}<span class="sl">read {absolute(z.checked_at)}</span>{/if}
				{:else if key === 'records'}{z.records}{#if z.dns01_domains.length}<span class="sl">DNS-01 for {z.dns01_domains.join(', ')}</span>{/if}
				{:else}
					<span class="acts">
						<button type="button" onclick={() => openToken(z.zone)}>Replace token<span class="sr"> of {z.zone}</span></button>
						<button type="button" onclick={() => removeZone(z)}>Remove<span class="sr"> {z.zone}</span></button>
					</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>

	<Card id="address" title="This server's address">
		{#snippet actions()}<button type="button" onclick={() => address?.open()}>Change address<span class="sr"> of this server</span></button>{/snippet}
		<AddressForm bind:this={address} ipv4={data.address.ipv4} ipv6={data.address.ipv6} onsay={(t) => void done(t)} onsaved={() => load()} />
	</Card>

	{#if data.pending_deletions.length}
		<section aria-labelledby="pending-h" data-testid="pending-deletions">
			<h2 id="pending-h">Waiting to be deleted</h2>
			<p>These records are still at Cloudflare. ServerDock tries again once a day.{#if data.hold}{' '}Not before you confirm this machine.{/if}</p>
			<ul class="rows" role="list">
				{#each pending as [name, records] (name)}
					<li>
						<span>{records.map(recordText).join('; ')}</span>
						{#if !data.hold}<button type="button" onclick={() => deleteNow(name, records)}>Delete now<span class="sr"> the records of {name}</span></button>{/if}
					</li>
				{/each}
			</ul>
		</section>
	{/if}
{/if}

<Dialog bind:this={tokenDialog} title={replacing ? `Replace the token of ${replacing}` : 'Add a zone'} dismissable={!busy} onclose={() => (token = '')} wide>
	<form novalidate onsubmit={saveToken} aria-busy={busy} data-hold={busy}>
		<p>Make a token for this one zone on <a href={TOKEN_PAGE} target="_blank" rel="noreferrer">Cloudflare's token page (opens in a new tab)</a>, with these permissions:</p>
		<table class="perms">
			<thead><tr><th scope="col">Permission</th><th scope="col">For</th></tr></thead>
			<tbody>{#each TOKEN_PERMISSIONS as p (p.permission)}<tr><th scope="row">{p.permission}</th><td>{p.use}</td></tr>{/each}</tbody>
		</table>
		<p>Limit the token to this one zone, to this server's address and to an end date (<a href={RESTRICT_PAGE} target="_blank" rel="noreferrer">restrict tokens (opens in a new tab)</a>). ServerDock warns when there is no end date; it cannot read back whether the address limit is set.</p>
		<Field id="zone-name" label="Zone" bind:value={zone} bind:el={zoneEl} error={zoneErr} autocomplete="off" readonly={!!replacing} hint="For example example.com" />
		<Field id="zone-token" label="API token" type="password" bind:value={token} bind:el={tokenEl} error={tokenErr} noManager hint="Stored encrypted and never shown again. ServerDock checks it by creating a test record and deleting it." />
		<p role="alert" class="error">{dlgError}</p>
		<p role="status" class="sr">{busy ? 'Asking Cloudflare…' : ''}</p>
		<div class="actions">
			<button type="button" onclick={() => tokenDialog?.close()} disabled={busy}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Checking the token…' : replacing ? 'Replace token' : 'Add zone'}</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={holdDialog} title="Does this machine replace the old one?" dismissable={!busy}>
	<form novalidate onsubmit={confirmMachine} aria-busy={busy}>
		<p>Confirm only if the old machine no longer runs, or no longer runs ServerDock.</p>
		{#if data?.hold?.pending_deletions.length}
			<p><StatusIcon name="warn" /> The next daily run then deletes these records:</p>
			<ul>{#each data.hold.pending_deletions as r (r.type + r.name + r.content)}<li>{recordText(r)}</li>{/each}</ul>
		{:else}
			<p>No record waits to be deleted.</p>
		{/if}
		<p>Enter this server's public address. Leave a field empty if it has none of that kind.</p>
		<Field id="hold-v4" label="Public IPv4 address" bind:value={v4} autocomplete="off" />
		<Field id="hold-v6" label="Public IPv6 address" bind:value={v6} autocomplete="off" />
		<p role="alert" class="error">{dlgError}</p>
		<p role="status" class="sr">{busy ? 'Asking Cloudflare…' : ''}</p>
		<div class="actions">
			<button type="button" onclick={() => holdDialog?.close()} disabled={busy}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Confirming…' : 'This machine replaces the old one'}</button>
		</div>
	</form>
</Dialog>

<!-- Last, so that it opens above the dialogs that ask for the action. -->

<style>
	section {
		margin: 0 0 1.5rem;
	}
	.banner h2 {
		margin-top: 0;
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.acts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	/* At twice the text size on a phone a card's column is narrower than a button's words. */
	.acts button {
		white-space: normal;
		min-width: 0;
		max-width: 100%;
		overflow-wrap: anywhere;
		padding-inline: 0.5rem;
	}
	.notes {
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
	ul.notes {
		list-style: none;
		padding: 0;
	}
	.rows {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.rows li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
		max-width: 44rem;
	}
	.perms {
		width: 100%;
		border-collapse: collapse;
		margin: 0 0 1rem;
	}
	.perms th,
	.perms td {
		text-align: left;
		vertical-align: top;
		padding: 0.375rem 0.5rem 0.375rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
</style>
