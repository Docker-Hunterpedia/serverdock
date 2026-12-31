<script lang="ts">
	// Turning the terminal on the server on and off, on the Terminal tab and under Settings.
	import StatusIcon from '../StatusIcon.svelte';
	import HostRun from './HostRun.svelte';
	import { readKeys, type HostKeys } from './jobs';
	import { srv } from './current.svelte';
	import { terminalOff, terminalOn } from './switches';
	import { loadErrorMessage } from '../services';
	import { keepFocus } from '../update.svelte';

	type Props = { on: boolean; account?: string; id: string; /** Read already, or none: it is read here. */ accounts?: HostKeys['accounts']; primary?: boolean; /** Why the accounts given are none yet. */ why?: string; onchange: () => void };
	let { on, account, id, accounts, primary = false, why = '', onchange }: Props = $props();
	let run: HostRun | undefined = $state();
	let own: HostKeys['accounts'] | undefined = $state();
	let error = $state('');
	let chosen = $state('');
	const list = $derived(accounts ?? own ?? []);
	// An account that is not root is offered first.
	const user = $derived(chosen || account || (list.find((a) => !a.can_become_root) ?? list[0])?.name || '');
	const picked = $derived(list.find((a) => a.name === user));
	const host = $derived(srv.host?.hostname ?? '');
	const nameless = $derived(!!picked?.can_become_root && !host);
	const reason = $derived(
		nameless ? 'The server’s name is not known, so the terminal cannot be turned on for a user with root rights.' : list.length || error ? '' : why || (accounts || own ? 'No Linux user was found, so the terminal cannot be turned on.' : 'Reading the Linux users…')
	);

	async function read() {
		error = '';
		try {
			own = (await readKeys()).accounts;
		} catch (e) {
			error = (await loadErrorMessage(e)) ?? '';
		}
	}
	$effect(() => {
		if (!on && !accounts && !own && !error) void read();
	});
</script>

<HostRun bind:this={run} />
{#if on}
	<button type="button" onclick={() => run?.ask(terminalOff(onchange))}>Turn off<span class="sr"> the terminal</span></button>
{:else}
	{#if error}<p role="alert"><StatusIcon name="error" /> {error} <button type="button" onclick={() => { keepFocus(); void read(); }}>Try again</button></p>{/if}
	<div class="field">
		<label for={id}>Linux user it runs as</label>
		<select {id} value={user} onchange={(e) => (chosen = e.currentTarget.value)} aria-disabled={!list.length ? 'true' : undefined} aria-describedby={picked?.can_become_root ? `${id}-root` : reason ? `${id}-why` : undefined}>
			{#each list as a (a.name)}<option value={a.name}>{a.name}{a.can_become_root ? ' (root)' : ''}</option>{/each}
		</select>
		{#if reason}<p class="hint" id="{id}-why">{reason}</p>{/if}
		{#if picked?.can_become_root}<p class="hint" id="{id}-root">This user is root or can become root without a password.</p>{/if}
	</div>
	<button type="button" class={{ primary }} aria-disabled={!picked || (picked.can_become_root && !host) ? 'true' : undefined} aria-describedby={reason ? `${id}-why` : undefined} onclick={() => picked && !(picked.can_become_root && !host) && run?.ask(terminalOn(picked.name, picked.can_become_root, host, onchange))}>{#if primary}Turn on terminal{:else}Turn on<span class="sr"> the terminal</span>{/if}</button>
{/if}

<style>
	/* Looks off, as it did with "disabled", and stays reachable so that its reason is heard. */
	select[aria-disabled='true'] {
		color: var(--muted);
		border-style: dashed;
		cursor: not-allowed;
	}
	.field {
		max-width: 18rem;
	}
	select {
		max-width: 100%;
	}
</style>
