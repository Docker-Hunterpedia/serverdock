<script lang="ts">
	// The server page's card for the shell on the server (plan 0047), and the list of open terminals. Root turns the
	// shell on at the server itself; here each shell takes the server's name and a code of its own.
	import { onMount } from 'svelte';
	import Card from '../Card.svelte';
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import OtpInput from '../OtpInput.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import TerminalView from './TerminalView.svelte';
	import { ApiError, runAction } from '../api';
	import { loadErrorMessage } from '../services';
	import type { components } from '../api-types';
	import { absolute } from '../time';

	type List = components['schemas']['TerminalListOutput'];
	type Row = NonNullable<List['terminals']>[number];

	let list = $state<List>();
	let loadError = $state('');
	let said = $state('');
	let name = $state('');
	let code = $state('');
	let confirmDialog: ConfirmDialog | undefined = $state();

	const shell = $derived(list?.shell);
	const open = $derived((list?.terminals ?? []).filter((t) => t.state !== 'ended'));
	const busy = $derived(open.some((t) => t.kind === 'host'));

	async function load() {
		try {
			list = await runAction<List>('terminal.list');
			loadError = '';
		} catch (e) {
			loadError = (await loadErrorMessage(e)) ?? '';
		}
	}
	onMount(load);

	async function start() {
		const server = shell?.server_name ?? '';
		const label = `this server as ${shell?.account}`;
		const typed = name.trim();
		const secret = code;
		return {
			target: () => label,
			open: async () => {
				if (typed !== server) throw new ApiError(0, 'confirm', `Type ${server} exactly.`);
				if (!/^\d{6}$/.test(secret)) throw new ApiError(0, 'code', 'Enter the 6 digits of your authenticator.');
				code = '';
				try {
					return await runAction<{ id: string; max_seconds: number }>('terminal.open_host', { code: secret }, undefined, typed);
				} catch (e) {
					if (e instanceof ApiError && e.code === 'invalid_code') {
						const left = e.failuresLeft === undefined ? '' : ` After ${e.failuresLeft} more wrong ${e.failuresLeft === 1 ? 'code' : 'codes'} you are signed out.`;
						throw new ApiError(e.status, e.code, `That code is wrong.${left}`);
					}
					throw e;
				}
			}
		};
	}

	async function end(t: Row) {
		const what = t.kind === 'host' ? `on this server as ${t.target}` : `in ${t.target}`;
		const ok = await confirmDialog?.ask({ title: `End the terminal of ${t.user} ${what}?`, lines: ['The shell stops, and so do the programs started from it.'], confirm: 'End terminal', danger: true });
		if (!ok) return;
		said = '';
		try {
			await runAction('terminal.end', { id: t.id });
			said = 'The terminal was told to end.';
		} catch (e) {
			said = (await loadErrorMessage(e)) ?? '';
		}
		await load();
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />

<Card id="shell" title="Shell on the server" testid="host-shell" landmark={false}>
	{#if loadError}<p class="txt" role="alert"><StatusIcon name="error" /> {loadError}</p>{/if}
	{#if !shell}
		{#if !loadError}<p class="note">Reading…</p>{/if}
	{:else if !shell.enabled}
		<p class="txt">The shell on the server is off. To turn it on, run this at the server itself: <code>sudo serverdock host-shell enable --user NAME</code></p>
	{:else}
		<TerminalView ident="host" {start} askAgain onchange={load}>
			{#snippet closed(openShell, opening)}
				<p class="txt">A shell on this server, as <strong>{shell.account}</strong>. Everything you start here ends with this shell. For system updates use <a href="/settings/updates">Settings › Updates</a>. It ends after 10 minutes without typing, and after 30 minutes at the latest.</p>
				{#if shell.can_root}<p class="txt" data-testid="host-shell-root"><StatusIcon name="warn" /> When the shell was turned on, this account could become root without a password.</p>{/if}
				<p class="txt">ServerDock records that you opened it, not what you type. What you type passes through the panel: do not type a password here that you would not give to the panel.</p>
				{#if busy}
					<p class="txt">A shell on the server is open already. End it below before you open another.</p>
				{:else}
					<form
						onsubmit={(e) => {
							e.preventDefault();
							openShell();
						}}
					>
						<p>
							<label for="host-shell-name">Type {shell.server_name} to confirm</label>
							<input id="host-shell-name" bind:value={name} autocomplete="off" autocapitalize="none" spellcheck="false" />
						</p>
						<div data-refocus><OtpInput id="host-shell-code" label="Code from your authenticator" bind:value={code} /></div>
						<div class="acts"><button type="submit" class="primary" aria-disabled={opening ? 'true' : undefined}>{opening ? 'Opening…' : 'Open shell'}</button></div>
					</form>
				{/if}
			{/snippet}
		</TerminalView>
	{/if}

	{#if list}
		<h3>Open terminals</h3>
		<p class="sr" role="status">{said}</p>
		{#if open.length === 0}
			<p class="note">No terminal is open.</p>
		{:else}
			<ul>
				{#each open as t (t.id)}
					<li>
						<span>{t.user}, {t.kind === 'host' ? `this server as ${t.target}` : t.target}, since {absolute(t.created_at)}</span>
						<button type="button" onclick={() => end(t)} aria-label={`End the terminal of ${t.user} in ${t.kind === 'host' ? 'this server' : t.target}`}>End</button>
					</li>
				{/each}
			</ul>
		{/if}
		<div class="acts"><button type="button" onclick={load}>Refresh the list</button></div>
	{/if}
</Card>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	ul {
		list-style: none;
		margin: 0 0 0.75rem;
		padding: 0;
	}
	li {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
		justify-content: space-between;
		padding: 0.25rem 0;
		border-top: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
</style>
