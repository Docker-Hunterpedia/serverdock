<script lang="ts">
	// A server's public address (plan 0041, dns.address_set): what ServerDock's DNS records point at. Saving changes no
	// record by itself: the records that hold another address are listed, and changed only when that is chosen.
	import { goto } from '$app/navigation';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, signedOutReason, unknownOutcome, withStepUp } from './api';
	import { publicAddress, recordText, type AddressChange } from './dns';
	import { mutationMessage } from './services';

	type Props = {
		/** An enrolled server's name; absent: the server ServerDock runs on. */
		server?: string;
		ipv4?: string;
		ipv6?: string;
		/** Addresses the panel already knows, offered in the dialog while none is entered, with where they come from. */
		known?: { addrs: string[]; from: string };
		/** Said in the page's status region. */
		onsay: (text: string) => void;
		/** The address was saved: the page reads it again. */
		onsaved: () => Promise<unknown>;
	};
	let { server, ipv4 = '', ipv6 = '', known, onsay, onsaved }: Props = $props();
	/** Set when the dialog opened with a known address filled in. */
	let filled = $state('');
	const where = $derived(server ?? 'this server');

	let dialog: Dialog | undefined = $state();
	let v4 = $state('');
	let v6 = $state('');
	let error = $state('');
	let busy = $state(false);
	let change: AddressChange | undefined = $state();
	/** The server's note for the records it did not get to speaks to an API caller: here the button below goes on. */
	const note = (n: string) => (n.startsWith('Not tried:') ? 'Not tried: Cloudflare did not answer or asked to wait. Use the button below to go on.' : n);
	const waiting = $derived((change?.records ?? []).filter((r) => !r.updated));
	/** The server has no address of this record's kind now: updating it deletes it. */
	const goes = (r: { type: string }) => !!change && !(r.type === 'A' ? change.ipv4 : r.type === 'AAAA' ? change.ipv6 : true);
	const dels = $derived(waiting.filter(goes));
	const records = (n: number) => (n === 1 ? 'record' : 'records');
	const action = $derived.by(() => {
		const d = dels.length;
		const c = waiting.length - d;
		if (!d) return c === 1 ? 'Change this record at Cloudflare' : `Change these ${c} records at Cloudflare`;
		if (!c) return d === 1 ? 'Delete this record at Cloudflare' : `Delete these ${d} records at Cloudflare`;
		return `Change ${c} ${records(c)} and delete ${d} ${records(d)} at Cloudflare`;
	});

	function open() {
		v4 = ipv4;
		v6 = ipv6;
		filled = '';
		if (!ipv4 && !ipv6) {
			const addrs = (known?.addrs ?? []).filter(publicAddress);
			v4 = addrs.find((a) => !a.includes(':')) ?? '';
			v6 = addrs.find((a) => a.includes(':')) ?? '';
			if (v4 || v6) filled = known?.from ?? '';
		}
		error = '';
		dialog?.open();
	}
	const send = (a: string, b: string, update: boolean) =>
		withStepUp(
			() => runAction<AddressChange>('dns.address_set', { ...(server ? { server } : {}), ipv4: a, ipv6: b, ...(update ? { update_records: true } : {}) }, giveUpAfter(60_000)),
			`to change the address of ${where}`,
			'Confirm'
		);

	async function run(a: string, b: string, update: boolean) {
		if (busy) return;
		busy = true;
		error = '';
		try {
			const out = await send(a, b, update);
			change = out;
			const n = out.records.filter((r) => !r.updated).length;
			const done = update ? `${out.records.length - n} of ${out.records.length} records done.` : out.ipv4 || out.ipv6 ? `The address of ${where} is saved.` : `The address of ${where} is forgotten.`;
			dialog?.close();
			onsay(n ? `${done} ${n} ${n === 1 ? 'record still holds' : 'records still hold'} another address: see below.` : done);
			// Not waited for: a slow reload must not keep the buttons here dead.
			void onsaved();
		} catch (e) {
			if (e instanceof Cancelled) error = 'Cancelled. Nothing was changed.';
			else if (!(e instanceof ApiError)) throw e;
			else if (e.status === 401) await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			else {
				error = e.code === 'network' ? unknownOutcome('close this and look at the address before trying again') : mutationMessage(e);
				if (e.code === 'network') void onsaved();
			}
			// Pressed outside the dialog (the records below): the page says it.
			if (error && !dialog?.opened()) onsay(error);
		} finally {
			busy = false;
		}
	}
	function save(e: SubmitEvent) {
		e.preventDefault();
		void run(v4.trim(), v6.trim(), false);
	}
</script>

<dl class="kv">
	<dt>IPv4</dt>
	<dd>{ipv4 || 'Not entered'}</dd>
	<dt>IPv6</dt>
	<dd>{ipv6 || 'Not entered'}</dd>
</dl>
<div class="actions"><button type="button" onclick={open}>Change address<span class="sr"> of {where}</span></button></div>

{#if change?.records.length}
	<div class="stale" data-testid="stale-records">
		<p>ServerDock's records that held another address:</p>
		<ul>
			{#each change.records as r (r.type + r.name + r.content)}
				<li>{recordText(r)}: {r.updated ? (goes(r) ? 'deleted' : 'changed') : 'not changed'}{r.note ? `. ${note(r.note)}` : ''}</li>
			{/each}
		</ul>
		{#if waiting.length}
			<p><StatusIcon name="warn" /> Until then, visitors of these names are sent to the other address.</p>
			{#if dels.length}
				<p><StatusIcon name="warn" /> No new address of their kind is entered, so these records are deleted, and their names stop pointing at {where}: {dels.map(recordText).join('; ')}.</p>
			{/if}
			<p role="status" class="sr">{busy ? 'Asking Cloudflare…' : ''}</p>
			<div class="actions">
				<!-- The address as the save answered it: the page's own may not have been read again yet. -->
				<button type="button" onclick={() => run(change?.ipv4 ?? '', change?.ipv6 ?? '', true)} aria-disabled={busy ? 'true' : undefined}>{action}</button>
			</div>
		{/if}
	</div>
{/if}

<Dialog bind:this={dialog} title="Address of {where}" dismissable={!busy}>
	<form novalidate onsubmit={save} aria-busy={busy}>
		<p>ServerDock's DNS records point at this public address. Saving changes no record: records that hold another address are listed, and you choose. Leave both empty to forget the address.</p>
		<p class="hint">{filled ? `Filled in with ${filled}: check it before you save.` : ''} Your hosting provider's control panel shows the public address of a server.</p>
		<Field id="addr-v4-{server ?? ''}" label="Public IPv4 address" bind:value={v4} autocomplete="off" />
		<Field id="addr-v6-{server ?? ''}" label="Public IPv6 address" bind:value={v6} autocomplete="off" />
		<p role="alert" class="error">{error}</p>
		<p role="status" class="sr">{busy ? 'Saving the address…' : ''}</p>
		<div class="actions">
			<button type="button" onclick={() => dialog?.close()} aria-disabled={busy ? 'true' : undefined} disabled={busy}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save address'}</button>
		</div>
	</form>
</Dialog>

<style>
	.stale {
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
</style>
