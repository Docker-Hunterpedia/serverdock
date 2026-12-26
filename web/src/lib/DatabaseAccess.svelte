<script lang="ts">
	// Database > Access from outside (plan 0043 D). Off unless an administrator opens it, to named addresses, after the
	// server has checked the database. "Open" is said only when the server says it.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { ApiError, Cancelled, giveUpAfter, planAction, runAction, unknownOutcome, withStepUp } from './api';
	import type { components } from './api-types';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { copyText } from './copy';
	import Field from './Field.svelte';
	import { focusStatus } from './focus';
	import PortActivity from './PortActivity.svelte';
	import PortState from './PortState.svelte';
	import { changeWords, isEveryone, linesOf, portNumber, type Port, type PortChange } from './ports';
	import { panelHost } from './services';

	type Props = {
		database: string;
		engine: string;
		onstatus: (s: string) => void;
		onalert: (s: string, links?: { id: string; text: string }[]) => Promise<void>;
		onstep: (why: string, verb: string) => void;
	};
	let { database, engine, onstatus, onalert, onstep }: Props = $props();
	const ref = untrack(() => database);
	/** MySQL brings its own certificate authority, and its clients check that, not the server's name. */
	const own = $derived(engine === 'mysql');

	/** null: off. undefined: not read. */
	let port: Port | null | undefined = $state();
	let failed = $state(false);
	let editing = $state(false);
	let outside = $state('');
	let ranges = $state('');
	let names = $state(panelHost());
	let errors: Record<string, string> = $state({});
	/** What the check found running with the database's password: each must be ticked. */
	let steps: { summary: string; list: string[] } | undefined = $state();
	let ticked: boolean[] = $state([]);
	let busy = $state(false);
	let confirm: ConfirmDialog | undefined = $state();

	// Only while the server says "checking" (and the page is seen) is it asked again; the result is announced once.
	let timer: ReturnType<typeof setTimeout> | undefined;
	export async function load() {
		clearTimeout(timer);
		const was = port?.state;
		try {
			const out = await runAction<{ ports: Port[] }>('ports.list', { service: ref });
			// An entry that was removed and is not confirmed closed is listed too: it must not read as "Off".
			port = out.ports.find((p) => p.database) ?? out.ports[0] ?? null;
			failed = false;
			if (port?.state === 'checking') {
				if (document.visibilityState !== 'hidden') timer = setTimeout(load, 3000);
			} else if (was === 'checking') onstatus(port && !port.removed ? changeWords({ port, applied: true }) : 'Access from outside was not opened.');
		} catch {
			failed = true;
			// The check was being waited for: its end must not go unsaid.
			if (was === 'checking') await onalert('Whether access is open could not be read. Choose Refresh to see how it stands.');
		}
	}
	const seen = () => document.visibilityState !== 'hidden' && port?.state === 'checking' && void load();
	/** Removed, and the server has not confirmed that the port is closed. */
	const closing = $derived(!!port?.removed);
	const detail = $derived(closing ? undefined : port?.database);
	onMount(async () => {
		await load();
		if (location.hash !== '#access') return;
		const title = document.getElementById('access-title');
		title?.setAttribute('tabindex', '-1');
		title?.focus();
	});
	onDestroy(() => {
		clearTimeout(timer);
		confirm?.close();
	});

	async function fail(e: unknown, unknown: string) {
		if (e instanceof Cancelled) return onstatus('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		await onalert(e.code === 'network' ? unknownOutcome(unknown) : e.message);
	}

	function edit() {
		editing = true;
		steps = undefined;
		outside = port ? String(port.public_port) : '';
		ranges = port?.allow.join('\n') ?? '';
		names = detail?.names.join('\n') ?? panelHost();
		errors = {};
		void tick().then(() => document.getElementById('access-port')?.focus());
	}

	/** The form goes, and the focus with it unless it is put back on the button that opened it. */
	async function cancel() {
		editing = false;
		steps = undefined;
		await tick();
		document.getElementById(port ? 'access-change' : 'access-setup')?.focus();
	}

	const input = () => ({ service: ref, public_port: portNumber(outside, 1024)!, allow: linesOf(ranges), names: linesOf(names) });

	/** The first step: the server runs every check that needs no connection, and says what runs with the password. */
	async function check(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		if (!portNumber(outside, 1024)) errs['access-port'] = 'A number from 1024 to 65535.';
		if (!linesOf(ranges).length) errs['access-ranges'] = 'Enter the addresses that may connect. A database is never opened to everyone.';
		else if (isEveryone(linesOf(ranges))) errs['access-ranges'] = 'This is everyone. A database is never opened to everyone.';
		if (!linesOf(names).length) errs['access-names'] = 'Enter the name or address your program connects to.';
		errors = errs;
		steps = undefined;
		// The summary names the field: its text alone does not say which one is meant.
		const field: Record<string, string> = { 'access-port': 'Port on this server', 'access-ranges': 'Addresses that may connect', 'access-names': 'Names your program connects to' };
		const links = Object.entries(errs).map(([id, text]) => ({ id, text: `${field[id]}: ${text}` }));
		if (links.length) return onalert('Nothing was changed. Check what is marked.', links);
		busy = true;
		onstatus('Checking what runs with the password…');
		onstep(`to open ${ref} to outside`, 'Check');
		try {
			const out = await withStepUp(() => planAction('databases.open_access', { ...input(), accept: [] }, giveUpAfter(30_000)));
			steps = { summary: out.summary, list: out.steps ?? [] };
			ticked = steps.list.map(() => false);
			onstatus('Checked. Read what is listed, then open access.');
			await tick();
			document.getElementById('access-steps')?.focus();
		} catch (err) {
			await fail(err, 'run the check again');
		} finally {
			busy = false;
		}
	}

	async function open() {
		if (busy || !steps) return;
		const i = ticked.findIndex((t) => !t);
		if (i >= 0) return onalert('Access was not opened.', [{ id: `access-step-${i}`, text: 'Tick every line to accept that it runs with the password.' }]);
		const accept = [...steps.list];
		const sent = input();
		if (!(await confirm?.ask({ title: `Open ${ref} to outside?`, lines: [`Port ${sent.public_port} of this server, for these addresses only: ${sent.allow.join(', ')}.`], warnings: ['While it is open, anyone at those addresses can try to sign in.'], confirm: 'Open access' }))) return onstatus('Cancelled. Nothing was changed.');
		busy = true;
		onstatus('Checking the database. This can take 30 seconds.');
		onstep(`to open ${ref} to outside`, 'Open access');
		try {
			const out = await withStepUp(() => runAction<components['schemas']['DatabasesOpenAccessOutput']>('databases.open_access', { ...sent, accept }, giveUpAfter(90_000)));
			steps = undefined;
			editing = false;
			// The state the answer says is the one the next read is compared with: a check that ended meanwhile is still said.
			port = out.port;
			onstatus(changeWords(out));
			await load();
			await focusStatus();
		} catch (err) {
			await fail(err, 'look at what is shown here before trying again');
		} finally {
			busy = false;
		}
	}

	async function close() {
		if (busy || !(await confirm?.ask({ title: `Close access to ${ref}?`, lines: ['The port is removed and its open connections are cut. Apps on this server are not affected.'], confirm: 'Close access', danger: true }))) return;
		busy = true;
		onstatus('Closing…');
		try {
			const out = await runAction<{ applied: boolean; notice?: string }>('databases.close_access', { service: ref });
			onstatus(out.applied ? 'Access from outside is closed.' : (out.notice ?? 'Removed, but the server has not confirmed that the port is closed.'));
			editing = false;
			await load();
			await focusStatus();
		} catch (err) {
			await fail(err, 'choose Refresh to see how it stands');
		} finally {
			busy = false;
		}
	}

	async function ca() {
		try {
			// MySQL has its own authority, read from that database; the others share the server's.
			const { pem } = await runAction<{ pem: string }>('databases.access_ca', { service: ref });
			const url = URL.createObjectURL(new Blob([pem], { type: 'application/x-pem-file' }));
			const a = document.createElement('a');
			a.href = url;
			// The name the connection string expects.
			a.download = own ? 'serverdock-mysql-ca.pem' : 'serverdock-ca.pem';
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 1000);
			onstatus('Download started.');
		} catch (e) {
			await fail(e, 'try the download again');
		}
	}
	const copy = async (text: string) => onstatus((await copyText(text)) ? 'Copied.' : 'Could not copy. Select the text and copy it yourself.');
</script>

<svelte:document onvisibilitychange={seen} />
<ConfirmDialog bind:this={confirm} />
<Card id="access" title="Access from outside" testid="access">
	<p class="note">For a program that runs somewhere else. It connects with TLS, from the addresses you list. Apps on this server do not need this.</p>
	{#if failed}
		<p><span aria-hidden="true">◌</span> Whether it is open could not be read. Choose Refresh to try again.</p>
	{:else if port === undefined}
		<p class="note">Reading…</p>
	{:else}
		{#if !port}
			<p>Off: nothing outside this server can reach the database.</p>
		{:else if closing}
			<p>Port {port.public_port}. <PortState state={port.state} reason={port.reason} /></p>
			<p>The access was removed, but the server has not confirmed that the port is closed. It is tried again by itself; until then the database may still be reachable. Choose Refresh to see how it stands.</p>
		{:else}
			<p>Port {port.public_port}. <PortState state={port.state} reason={port.reason} /></p>
			<p class="wrap">Who may connect: <bdi>{port.allow.join(', ')}</bdi></p>
			{#if detail}
				{#if detail.url}
					<p class="wrap">Connection string (the password is in the variable <code>{detail.password_variable}</code>, on the service’s Environment tab):<br /><code><bdi>{detail.url}</bdi></code></p>
				{:else}
					<p>The connection string cannot be shown: the database’s variables cannot be read. The port is still set up.</p>
				{/if}
				<p class="wrap">{detail.ca_usage}</p>
				<p class="wrap">{own ? 'Names to connect to:' : 'The certificate is made for:'} <bdi>{detail.names.join(', ')}</bdi></p>
			{/if}
			<p class="hint">Give the certificate authority to your program only; do not install it system-wide.</p>
			<div class="actions">
				{#if detail?.url}<button type="button" onclick={() => copy(detail.url)}>Copy<span class="sr"> connection string</span></button>{/if}
				<button type="button" onclick={ca}>Download certificate authority</button>
				<button type="button" id="access-change" onclick={edit}>Change access</button>
				<button type="button" onclick={close} aria-disabled={busy ? 'true' : undefined}>Close access</button>
				<PortActivity service={ref} proto="tcp" port={port.public_port} />
			</div>
			<p class="hint">While it is open, changes that run something with the password need a fresh code, and API tokens cannot make them. Upgrades and volume switches need it closed. Not checked: users you made inside the database, and what an app does with its password.</p>
		{/if}
		{#if !port && !editing}
			<div class="actions"><button type="button" id="access-setup" onclick={edit}>Set up access</button></div>
		{:else if editing && !closing}
			<form novalidate onsubmit={check} oninput={() => (steps = undefined)}>
				<Field id="access-port" label="Port on this server" bind:value={outside} inputmode="numeric" error={errors['access-port']} hint="1024 to 65535. 20 connections at once, 10 from one address." />
				{#each [{ id: 'access-ranges', label: 'Addresses that may connect', hint: 'One per line, none wider than /16 (IPv6: /32). At most 50.' }, { id: 'access-names', label: 'Names your program connects to', hint: `Host names or IP addresses of this server, one per line. ${own ? 'The first one goes into the connection string.' : 'The certificate is made for them.'}` }] as f (f.id)}
					<div class="field">
						<label for={f.id}>{f.label}</label>
						{#if f.id === 'access-ranges'}
							<textarea id={f.id} rows="3" bind:value={ranges} spellcheck="false" autocapitalize="none" aria-invalid={errors[f.id] ? 'true' : undefined} aria-describedby="{f.id}-hint{errors[f.id] ? ` ${f.id}-error` : ''}"></textarea>
						{:else}
							<textarea id={f.id} rows="2" bind:value={names} spellcheck="false" autocapitalize="none" aria-invalid={errors[f.id] ? 'true' : undefined} aria-describedby="{f.id}-hint{errors[f.id] ? ` ${f.id}-error` : ''}"></textarea>
						{/if}
						<p id="{f.id}-hint" class="hint">{f.hint}</p>
						{#if errors[f.id]}<p id="{f.id}-error" class="error">{errors[f.id]}</p>{/if}
					</div>
				{/each}
				<div class="actions">
					<button type="submit" aria-disabled={busy ? 'true' : undefined}>Check</button>
					<button type="button" onclick={cancel}>Cancel</button>
				</div>
			</form>
			{#if steps}
				<h3 id="access-steps" tabindex="-1">Before it opens</h3>
				<p><bdi>{steps.summary}</bdi></p>
				{#if steps.list.length}
					<fieldset>
						<legend>These run with the database’s password. Tick each one.</legend>
						{#each steps.list as s, i (i)}<label class="opt"><input id="access-step-{i}" type="checkbox" bind:checked={ticked[i]} /> <span><bdi>{s}</bdi></span></label>{/each}
					</fieldset>
				{/if}
				<div class="actions"><button type="button" class="primary" onclick={open} aria-disabled={busy ? 'true' : undefined}>Open access</button></div>
			{/if}
		{/if}
	{/if}
</Card>

<style>
	fieldset {
		min-width: 0;
	}
	.wrap,
	span {
		overflow-wrap: anywhere;
	}
	.opt {
		display: flex;
		align-items: flex-start;
		gap: 0.5rem;
		min-height: var(--target);
	}
	textarea {
		width: 100%;
		max-width: 28rem;
	}
</style>
