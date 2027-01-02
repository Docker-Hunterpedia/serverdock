<script lang="ts">
	// The Terminal tab of the server (plan 0047), and the list of open terminals. The terminal is turned on here or at the
	// server itself (plan 0049); each shell takes the server's name and a code of its own.
	import { afterRunning } from '../host/run.svelte';
	import { onDestroy, onMount, tick } from 'svelte';
	import Card from '../Card.svelte';
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import OtpInput from '../OtpInput.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import TerminalView from './TerminalView.svelte';
	import { ApiError, Cancelled, runAction } from '../api';
	import { loadErrorMessage } from '../services';
	import type { components } from '../api-types';
	import { absolute } from '../time';
	import TerminalSwitch from '../host/TerminalSwitch.svelte';
	import { readSettings } from '../host/jobs';
	import { srv } from '../host/current.svelte';

	type List = components['schemas']['TerminalListOutput'];
	type Row = NonNullable<List['terminals']>[number];

	let list = $state<List>();
	let loadError = $state('');
	let said = $state('');
	let failed = $state(false);
	/** What one of the two fields was refused for; it is shown at the field, which gets the focus. */
	let wrong = $state<{ field: 'name' | 'code'; text: string }>();
	let listHeading: HTMLHeadingElement | undefined = $state();
	let name = $state('');
	let code = $state('');
	let confirmDialog: ConfirmDialog | undefined = $state();

	const shell = $derived(list?.shell);
	// One that ended but may still run a process is not gone.
	const open = $derived((list?.terminals ?? []).filter((t) => t.state !== 'ended' || t.may_still_run));
	const busy = $derived(open.some((t) => t.kind === 'host' && t.state !== 'ended'));

	async function load() {
		try {
			list = await runAction<List>('terminal.list');
			loadError = '';
		} catch (e) {
			loadError = (await loadErrorMessage(e)) ?? '';
		}
	}
	onMount(load);
	let gone = false;
	onDestroy(() => (gone = true));

	// Turned off at the server itself, only the server turns it on: the panel then gives the command.
	const buttons = $derived(srv.jobs?.state === 'on');
	let atConsole = $state<boolean>();
	$effect(() => {
		if (!buttons || !shell || shell.enabled || atConsole !== undefined) return;
		readSettings().then(
			(s) => (atConsole = !s.read || s.terminal.state === 'off_console'),
			() => (atConsole = true)
		);
	});
	const turned = () => {
		if (gone) return;
		atConsole = undefined;
		void load();
	};

	async function start() {
		const server = shell?.server_name ?? '';
		const label = `this server as ${shell?.account}`;
		const typed = name.trim();
		const secret = code;
		wrong = undefined;
		// A refusal of a field is said at the field, not above the form.
		const refuse = (field: 'name' | 'code', text: string) => {
			wrong = { field, text };
			return new Cancelled();
		};
		return {
			target: () => label,
			open: async () => {
				if (typed !== server) throw refuse('name', `Type ${server} exactly.`);
				if (!/^\d{6}$/.test(secret)) throw refuse('code', 'Enter the 6 digits of your authenticator.');
				code = '';
				try {
					return await runAction<{ id: string; attach_key: string; max_seconds: number }>('terminal.open_host', { code: secret }, undefined, typed);
				} catch (e) {
					if (e instanceof ApiError && e.code === 'invalid_code') {
						const left = e.failuresLeft === undefined ? '' : ` After ${e.failuresLeft} more wrong ${e.failuresLeft === 1 ? 'code' : 'codes'} you are signed out.`;
						throw refuse('code', `That code is wrong.${left}`);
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
		failed = false;
		try {
			await runAction('terminal.end', { id: t.id });
			said = 'The terminal was told to end.';
		} catch (e) {
			failed = true;
			said = `The terminal was not ended. ${(await loadErrorMessage(e)) ?? ''}`;
		}
		await load();
		if (failed) return;
		// The row, and its button, are gone.
		await tick();
		listHeading?.focus();
	}

	async function refresh() {
		said = '';
		failed = false;
		await load();
		if (!loadError) said = 'The list is up to date.';
	}
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(turned));
</script>

<ConfirmDialog bind:this={confirmDialog} />

<Card id="shell" title={shell?.enabled ? `${shell.account} on this server` : 'Terminal on the server'} testid="host-shell" landmark={false}>
	{#snippet actions()}{#if shell?.enabled && buttons}<TerminalSwitch id="tuser" on account={shell.account} onchange={turned} />{/if}{/snippet}
	{#if loadError}<p class="txt" role="alert"><StatusIcon name="error" /> {loadError}</p>{/if}
	{#if !shell}
		{#if !loadError}<p class="note">Reading…</p>{/if}
	{:else if !shell.enabled}
		<div class="off">
			<p><b>The terminal is off.</b></p>
			<p class="note">Turned on, administrators can type commands on this server, so whoever takes over the dashboard can too.</p>
			{#if buttons && atConsole === false}<TerminalSwitch id="tuser" on={false} primary onchange={turned} />
			{:else if buttons && atConsole === undefined}<p class="note">Reading…</p>
			{:else}<p>To turn it on, run this at the server itself: <code>sudo serverdock host-shell enable --user NAME</code></p>{/if}
		</div>
	{:else}
		<TerminalView ident="host" {start} askAgain lostMayRun={false} onchange={load}>
			{#snippet closed(openShell, opening)}
				<p class="txt">A shell on this server, as <strong>{shell.account}</strong>. Everything you start here ends with this shell, except work handed to cron, systemd-run or another login, and shells started with sudo -i or su -. A command that must not be cut off: <code>sudo systemd-run --unit=NAME COMMAND</code>, if this account may use sudo, or SSH. For system updates use <a href="/servers/local/updates">Updates</a>. It ends after 10 minutes without typing, and after 30 minutes at the latest.</p>
				{#if shell.can_root}<p class="txt" data-testid="host-shell-root"><StatusIcon name="warn" /> When the shell was turned on, this account could become root without a password.</p>{/if}
				<p class="txt">ServerDock records that you opened it, not what you type. What you type passes through the panel: do not type a password here that you would not give to the panel.</p>
				{#if busy}
					<p class="txt">A shell on the server is open already. End it below before you open another.</p>
				{:else}
					<form
						oninput={() => (wrong = undefined)}
						onsubmit={(e) => {
							e.preventDefault();
							openShell();
						}}
					>
						<p class="field name">
							<label for="host-shell-name">Type {shell.server_name} to confirm</label>
							<input id="host-shell-name" bind:value={name} autocomplete="off" autocapitalize="none" spellcheck="false" data-refocus={wrong?.field === 'name' ? true : undefined} aria-invalid={wrong?.field === 'name' ? 'true' : undefined} aria-describedby={wrong?.field === 'name' ? 'host-shell-name-error' : undefined} />
							{#if wrong?.field === 'name'}<span class="error" id="host-shell-name-error" role="alert"><StatusIcon name="error" /> {wrong.text}</span>{/if}
						</p>
						<div class="code" data-refocus={wrong?.field === 'name' ? undefined : true}>
							<OtpInput id="host-shell-code" label="Code from your authenticator" bind:value={code} invalid={wrong?.field === 'code'} describedby={wrong?.field === 'code' ? 'host-shell-code-error' : undefined} />
							{#if wrong?.field === 'code'}<p class="error" id="host-shell-code-error" role="alert"><StatusIcon name="error" /> {wrong.text}</p>{/if}
						</div>
						<div class="acts"><button type="submit" class="primary" aria-disabled={opening ? 'true' : undefined}>{opening ? 'Opening…' : 'Open shell'}</button></div>
					</form>
				{/if}
			{/snippet}
		</TerminalView>
	{/if}

	{#if list}
		<div class="listhead"><h3 tabindex="-1" bind:this={listHeading}>Open terminals</h3><button type="button" onclick={refresh}>Refresh the list</button></div>
		<p class={said ? "txt" : "sr"} role="status">{#if failed}<StatusIcon name="error" />{/if} {said}</p>
		{#if open.length === 0}
			<p class="note">No terminal is open.</p>
		{:else}
			<ul>
				{#each open as t (t.id)}
					<li>
						<span>{t.user}, {t.kind === 'host' ? `this server as ${t.target}` : t.target}, since {absolute(t.created_at)}{t.state === 'waiting' ? ', not connected yet' : ''}</span>
						{#if t.state === 'ended'}
							<span><StatusIcon name="warn" /> Ended; a process may still run. Restart the app to end it.</span>
						{:else}
							<button type="button" onclick={() => end(t)} aria-label={`End the terminal of ${t.user} in ${t.kind === 'host' ? 'this server' : t.target}`}>End</button>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
			{/if}
</Card>

<style>
	/* The heading of the open terminals, with what reads them again. */
	.listhead {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
	}
	.off {
		max-width: 34rem;
	}
	.off p {
		margin: 0 0 0.75rem;
	}
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	.name {
		max-width: 22rem;
	}
	.name .error {
		display: block;
	}
	.code {
		max-width: 22rem;
		margin-bottom: 0.75rem;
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
