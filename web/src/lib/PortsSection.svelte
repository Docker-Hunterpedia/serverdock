<script lang="ts">
	import { MOVED_REASON } from './services';
	// Service > Settings > TCP and UDP ports (plan 0043 D): a port of the app reached directly, without the proxy. A change
	// applies at once, after a confirmation. "Open" is said only when the server says it.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import Alerts from './Alerts.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import { unlessLost } from './labels';
	import PortActivity from './PortActivity.svelte';
	import PortState from './PortState.svelte';
	import { changeWords, isEveryone, linesOf, portName, portNumber, whoMayConnect, wideRanges, type Port, type PortChange } from './ports';
	import type { ServiceCtx } from './servicectx.svelte';

	let { ctx }: { ctx: ServiceCtx } = $props();
	const ref = untrack(() => ctx.ref);

	let ports: Port[] | undefined = $state();
	let failed = $state(false);
	/** False: the server could not be asked, so an empty list does not say that nothing is open. */
	let answered = $state(true);
	let editing: Port | undefined = $state();
	let proto = $state('tcp');
	let outside = $state('');
	let inside = $state('');
	let who = $state('list');
	let ranges = $state('');
	let errors: Record<string, string> = $state({});
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	const several = $derived((ctx.service?.replicas ?? 1) > 1);
	const outgoing = $derived((portNumber(outside) ?? 0) >= 32768 && (portNumber(outside) ?? 0) <= 60999);

	async function load() {
		try {
			const out = await runAction<{ ports: Port[]; answered: boolean }>('ports.list', { service: ref });
			ports = out.ports;
			answered = out.answered;
			failed = false;
		} catch {
			failed = true;
		}
	}
	let before: (() => void) | undefined;
	onMount(async () => {
		before = ctx.extraRefresh;
		ctx.extraRefresh = () => (before?.(), void load());
		await load();
		if (location.hash === '#ports') document.getElementById('h-ports')?.focus();
	});
	onDestroy(() => {
		ctx.extraRefresh = before;
		confirm?.close();
	});

	/** One change: the server's refusal as it is; the answer says what became of the port. */
	async function send(name: 'ports.set' | 'ports.close' | 'ports.confirm', input: object, done: (out: PortChange) => string) {
		busy = true;
		summary = null;
		links = [];
		status = 'Sending…';
		try {
			const out = await runAction<PortChange>(name, input as never);
			status = done(out);
			await load();
			return true;
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			status = '';
			if (e.status === 401) return void (await ctx.fail(e));
			summary = unlessLost(e.code, 'Nothing was changed: ', e.message);
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}

	const key = (p: Port) => ({ service: ref, proto: p.proto, public_port: p.public_port });

	function change(p?: Port) {
		editing = p;
		proto = p?.proto ?? 'tcp';
		outside = p ? String(p.public_port) : '';
		inside = p ? String(p.container_port) : '';
		who = p?.public ? 'all' : 'list';
		ranges = p?.allow.join('\n') ?? '';
		errors = {};
		summary = null;
		links = [];
		void tick().then(() => document.getElementById(p ? 'port-inside' : 'h-ports')?.focus());
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const pub = portNumber(outside, 1024);
		const app = portNumber(inside);
		const allow = who === 'list' ? linesOf(ranges) : [];
		const errs: Record<string, string> = {};
		if (!pub) errs['port-outside'] = 'A number from 1024 to 65535.';
		if (!app) errs['port-inside'] = 'A number from 1 to 65535.';
		if (who === 'list' && !allow.length) errs['port-ranges'] = 'Enter at least one address or range, or choose Everyone on the internet.';
		else if (who === 'list' && isEveryone(allow)) errs['port-ranges'] = 'This is everyone: choose Everyone on the internet.';
		errors = errs;
		status = '';
		summary = null;
		// The summary names the field: its text alone does not say which one is meant.
		const field: Record<string, string> = { 'port-outside': 'Port on this server', 'port-inside': 'Port of the app', 'port-ranges': 'Addresses or ranges' };
		links = Object.entries(errs).map(([id, text]) => ({ id, text: `${field[id]}: ${text}` }));
		if (links.length) {
			summary = 'Nothing was changed. Check what is marked.';
			await tick();
			return alerts?.focus();
		}
		const name = portName({ proto, public_port: pub! });
		const ok = await confirm?.ask({
			title: editing ? `Change ${name}?` : `Open ${name} on ${ref}?`,
			lines: [`Connections to ${name} of this server go to port ${app} of the app. This applies now, without a deploy.`],
			warnings: [
				who === 'all' ? 'Everyone on the internet can connect, unless your host’s firewall blocks the port.' : `Only these can connect: ${allow.join(', ')}.`,
				...(wideRanges(allow).length ? [`Very wide, a large part of the internet: ${wideRanges(allow).join(', ')}.`] : []),
				'The traffic skips the proxy: no HTTPS, and none of the app’s sign-in or protection.'
			],
			confirm: editing ? 'Change port' : 'Open port'
		});
		if (!ok) return void (status = 'Cancelled. Nothing was changed.');
		const input = { service: ref, proto, public_port: pub!, container_port: app!, ...(who === 'all' ? { public: true } : { allow }) };
		if (await send('ports.set', input, changeWords)) {
			editing = undefined;
			outside = inside = ranges = '';
			who = 'list';
			// The line that says what became of it can be far above the button.
			await tick();
			alerts?.focusStatus();
		}
	}

	async function close(p: Port) {
		const name = portName(p);
		if (!(await confirm?.ask({ title: `Close ${name}?`, lines: ['The port is removed and its open connections are cut.'], confirm: 'Close port', danger: true }))) return;
		const done = (out: PortChange) => (out.applied ? `${name} is closed and removed.` : `${name}: ${out.notice || 'removed, but not confirmed closed'}.`);
		if (await send('ports.close', key(p), done)) {
			if (editing) change();
			document.getElementById('h-ports')?.focus();
		}
	}

	async function release(p: Port) {
		if (!(await confirm?.ask({ title: `Open ${portName(p)} again?`, lines: ['It is held since the state was restored.'], warnings: [`Who can connect: ${whoMayConnect(p)}.`], confirm: 'Open it again' }))) return;
		if (await send('ports.confirm', key(p), changeWords)) document.getElementById('h-ports')?.focus();
	}

	// "Try again" goes when the port opens: the focus goes to the section.
	async function retry(p: Port) {
		if (await send('ports.set', { ...key(p), container_port: p.container_port, ...(p.public ? { public: true } : { allow: p.allow }) }, changeWords)) document.getElementById('h-ports')?.focus();
	}
</script>

<ConfirmDialog bind:this={confirm} />
<section aria-labelledby="h-ports" id="ports">
	<h2 id="h-ports" tabindex="-1">TCP and UDP ports</h2>
	<p class="note">For programs that do not speak web, such as a game server or MQTT: a port of this server goes straight to a port of the app. A change applies at once.</p>
	<ul class="hint">
		<li>Every deploy of the app, and every restart or update of ServerDock, cuts the open connections.</li>
		<li>The traffic skips the proxy, its sign-in and its protection.</li>
		<li>People behind one shared address share a limit: 32 connections per port, 64 in all.</li>
		{#if several}<li>Traffic goes to one copy of the app, the first that runs.</li>{/if}
	</ul>
	<Alerts error={summary} {links} {status} bind:this={alerts} />

	{#if failed}
		<p><span aria-hidden="true">◌</span> The ports could not be read. Use Refresh to try again.</p>
	{:else if !ports}
		<p class="note">Reading the ports…</p>
	{:else if !ports.length}
		<p>{answered ? 'No port is open.' : 'No port is saved. Whether one is still open could not be checked.'}</p>
	{:else}
		<ul class="plain" role="list">
			{#each ports as p (portName(p))}
				<li data-testid="port">
					<p><strong>{portName(p)}</strong> to port {p.container_port} of the app. <PortState state={p.state} reason={p.reason} /></p>
					<p class="small">Who may connect: <bdi>{whoMayConnect(p)}</bdi></p>
					<div class="actions">
						{#if p.state === 'held'}
							<button type="button" onclick={() => release(p)} aria-disabled={busy ? 'true' : undefined}>Confirm<span class="sr"> {portName(p)}</span></button>
						{:else}
							<button type="button" onclick={() => change(p)}>Change<span class="sr"> {portName(p)}</span></button>
							{#if p.state === 'closed'}<button type="button" onclick={() => retry(p)} aria-disabled={busy ? 'true' : undefined}>Try again<span class="sr"> {portName(p)}</span></button>{/if}
						{/if}
						<button type="button" onclick={() => close(p)} aria-disabled={busy ? 'true' : undefined}>{p.state === 'held' ? 'Remove' : 'Close'}<span class="sr"> {portName(p)}</span></button>
						<PortActivity service={ref} proto={p.proto} port={p.public_port} />
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	<form novalidate onsubmit={save}>
		<h3>{editing ? `Change ${portName(editing)}` : 'Open a port'}</h3>
		{#if !editing}
			<fieldset>
				<legend>Protocol</legend>
				<label class="opt"><input type="radio" name="port-proto" value="tcp" bind:group={proto} /> TCP</label>
				<label class="opt"><input type="radio" name="port-proto" value="udp" bind:group={proto} /> UDP</label>
			</fieldset>
			<Field id="port-outside" label="Port on this server" bind:value={outside} inputmode="numeric" error={errors['port-outside']} hint={outgoing ? 'Ports 32768 to 60999 are also used by outgoing connections: this one may be taken when ServerDock starts.' : '1024 to 65535. Not one that ServerDock, SSH or another app uses.'} />
		{/if}
		<Field id="port-inside" label="Port of the app" bind:value={inside} inputmode="numeric" error={errors['port-inside']} hint="Where the app listens inside its container. Not its web port over TCP." />
		<fieldset>
			<legend>Who may connect</legend>
			<label class="opt"><input type="radio" name="port-who" value="list" bind:group={who} /> Only these addresses</label>
			<label class="opt"><input type="radio" name="port-who" value="all" bind:group={who} /> Everyone on the internet</label>
		</fieldset>
		{#if who === 'list'}
			<div class="field">
				<label for="port-ranges">Addresses or ranges</label>
				<textarea id="port-ranges" rows="3" bind:value={ranges} spellcheck="false" autocomplete="off" autocapitalize="none" aria-invalid={errors['port-ranges'] ? 'true' : undefined} aria-describedby="port-ranges-hint{errors['port-ranges'] ? ' port-ranges-error' : ''}"></textarea>
				<p id="port-ranges-hint" class="hint">One per line, for example 203.0.113.7 or 198.51.100.0/24. At most 50.</p>
				{#if errors['port-ranges']}<p id="port-ranges-error" class="error">{errors['port-ranges']}</p>{/if}
			</div>
		{/if}
		<div class="actions">
			{#if !ctx.moved}<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{editing ? 'Change port' : 'Open port'}</button>{/if}
			{#if editing}<button type="button" onclick={() => change()}>Cancel change</button>{/if}
		</div>
		{#if ctx.moved}<p class="hint" data-testid="moved-reason">{MOVED_REASON}</p>{/if}
	</form>
</section>

<style>
	fieldset {
		min-width: 0;
	}
	.plain p {
		margin: 0 0 0.5rem;
		overflow-wrap: anywhere;
	}
	.opt {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	textarea {
		width: 100%;
		max-width: 28rem;
	}
</style>
