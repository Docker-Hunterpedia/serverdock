<script lang="ts">
	import Line from './Line.svelte';
	import Card from './Card.svelte';
	import { isAdmin } from './me.svelte';
	import StatusIcon from './StatusIcon.svelte';
	// Settings › Security › Passkeys (plan 0013). Adding needs the panel domain and fresh
	// two-factor; removing works anywhere (fresh two-factor too). The page owns the alert
	// and the step-up dialog: this section reports through onstatus and onerror.
	import { onMount, tick } from 'svelte';
	import { runAction, withStepUp, type ActionInput } from './api';
	import { createPasskey, PasskeyCancelled, passkeySupported, type PasskeyCreation, type PasskeyRow } from './passkey';
	import { absolute } from './time';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';

	type Props = { onstatus: (msg: string) => void; onerror: (e: unknown) => Promise<void> };
	let { onstatus, onerror }: Props = $props();

	let passkeys: PasskeyRow[] = $state([]);
	let available = $state(false);
	let panelDomain = $state('');
	let loaded = $state(false);
	let name = $state('');
	let nameError = $state('');
	let busy = $state(false);
	let confirm: ConfirmDialog | undefined = $state();
	let dlg: Dialog | undefined = $state();
	let dmsg = $state('');
	const supported = passkeySupported();

	async function load() {
		const r = await runAction<{ passkeys: PasskeyRow[]; available: boolean; panel_domain: string }>('auth.passkeys_list');
		passkeys = r.passkeys;
		available = r.available;
		panelDomain = r.panel_domain;
		loaded = true;
	}
	onMount(() => {
		load().catch(onerror);
	});

	async function add(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		nameError = '';
		const n = name.trim();
		if (!n || [...n].length > 64) {
			nameError = 'Give the passkey a name of 1 to 64 characters, for example “work laptop”.';
			document.getElementById('passkey-name')?.focus();
			return;
		}
		busy = true;
		dmsg = 'Starting…';
		try {
			const opts = await withStepUp(() => runAction<PasskeyCreation>('auth.passkey_register_begin'));
			dmsg = 'Follow your browser’s steps to create the passkey.';
			const response = await createPasskey(opts);
			await withStepUp(() => runAction('auth.passkey_register', { name: n, response: response as ActionInput<'auth.passkey_register'>['response'] }));
			name = '';
			dlg?.close();
			await load();
			onstatus(`Passkey “${n}” added. You can now sign in with it at ${panelDomain}.`);
			await tick();
			document.getElementById('passkeys-heading')?.focus();
		} catch (err) {
			if (err instanceof PasskeyCancelled) dmsg = 'No passkey was added: the browser’s request was cancelled.';
			else {
				onstatus('');
				dlg?.close();
				await onerror(err);
			}
		} finally {
			busy = false;
		}
	}

	async function remove(p: PasskeyRow) {
		const ok = await confirm!.ask({
			title: 'Remove this passkey?',
			lines: [`“${p.name}” stops working at once. Your password, authenticator app and recovery codes are not changed.`],
			confirm: 'Remove passkey'
		});
		if (!ok) return;
		try {
			await withStepUp(() => runAction('auth.passkey_remove', { id: p.id }));
			passkeys = passkeys.filter((x) => x.id !== p.id);
			onstatus(`Passkey “${p.name}” removed.`);
			await tick();
			document.getElementById('passkeys-heading')?.focus();
		} catch (err) {
			await onerror(err);
		}
	}
</script>

<div data-table="passkeys">
<Card id="passkeys" headingId="passkeys-heading" title="Passkeys" testid="passkeys">
	{#snippet actions()}
		{#if loaded && supported && available}<button type="button" onclick={() => dlg?.open()}>Add a passkey…</button>{/if}
	{/snippet}
	<p class="hint">
		A passkey signs you in with your device’s screen lock instead of a password and code. It works only at the panel’s domain. Your authenticator app and recovery codes keep working.
	</p>
	{#if loaded}
		<ResponsiveTable
			caption="Passkeys"
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'kind', label: 'Kind', phone: 'detail' },
				{ key: 'added', label: 'Added', phone: 'row' },
				{ key: 'used', label: 'Last used', phone: 'row' },
				{ key: 'state', label: 'State', phone: 'state' },
				{ key: 'action', label: 'Action', phone: 'action' }
			]}
			rows={passkeys}
			rowKey={(p) => p.id}
			rowLabel={(p) => p.name}
			empty="No passkeys yet."
		>
			{#snippet phone(p)}
				<Line about="passkey {p.name}" menu={[{ label: 'Remove', danger: true, onpick: () => remove(p) }]} facts={[p.backup_eligible ? 'Synced passkey' : 'Device-bound passkey', `added ${absolute(p.created_at)}`, p.last_used_at ? `last used ${absolute(p.last_used_at)}` : 'never used']}>
					{#snippet name()}{p.name}{/snippet}
					{#snippet badge()}{#if p.usable_here}<span><span aria-hidden="true">●</span> Usable</span>{:else}<span><StatusIcon name="warn" /> Not usable</span>{/if}{/snippet}
					{#snippet note()}{p.usable_here ? `Usable at ${p.rp_id}` : `Not usable here: made for ${p.rp_id}`}{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(p, key)}
				{#if key === 'name'}{p.name}
				{:else if key === 'kind'}{p.backup_eligible ? 'Synced passkey' : 'Device-bound passkey'}
				{:else if key === 'added'}{absolute(p.created_at)}
				{:else if key === 'used'}{p.last_used_at ? absolute(p.last_used_at) : 'Never'}
				{:else if key === 'state'}
					{#if p.usable_here}<span aria-hidden="true">●</span> Usable at {p.rp_id}
					{:else}<StatusIcon name="warn" /> Not usable: made for {p.rp_id}{/if}
				{:else}
					<button type="button" class="row-action" onclick={() => remove(p)}>Remove<span class="sr"> passkey {p.name}</span></button>
				{/if}
			{/snippet}
		</ResponsiveTable>

		{#if !supported}
			<p class="hint">This browser cannot use passkeys here.</p>
		{:else if !available}
			<p class="hint" data-testid="passkey-elsewhere">
				{#if panelDomain}To add a passkey, open the panel at <a href="https://{panelDomain}/settings/security/passkeys">https://{panelDomain}</a>.{:else}Passkeys need a panel domain with a trusted certificate. {isAdmin() ? 'Set one in Settings › Panel first.' : 'An administrator can set one.'}{/if}
			</p>
		{/if}
	{/if}
</Card>
</div>

<ConfirmDialog bind:this={confirm} />
<Dialog bind:this={dlg} title="Add a passkey" onclose={() => ((name = ''), (nameError = ''), (dmsg = ''))}>
	<form onsubmit={add} aria-busy={busy} novalidate>
		<p role="status" class="hint">{dmsg}</p>
		<Field id="passkey-name" label="Passkey name" bind:value={name} autocomplete="off" hint="Which device or key it is, for example “work laptop”." error={nameError} />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Add passkey…</button>
			<button type="button" onclick={() => dlg?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>
