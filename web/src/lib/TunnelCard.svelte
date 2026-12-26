<script lang="ts">
	// A server's Cloudflare tunnel (plan 0041, 41-E and 41-F). The account token is typed into one dialog, used once by the
	// server and wiped here when the dialog closes. The server's warnings are shown whole.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, signedOutReason, unknownOutcome, withStepUp } from './api';
	import { TUNNEL_GUIDE, tunnelState, tunnelStatus, type Schemas } from './dns';
	import { loadErrorMessage, mutationMessage } from './services';

	type Props = {
		/** An enrolled server's name; absent: the server ServerDock runs on. */
		server?: string;
		/** Said in the page's status region, which takes focus. */
		onsay: (text: string) => void;
	};
	let { server, onsay }: Props = $props();
	const where = $derived(server ?? 'this server');

	type Tunnel = Schemas['TunnelStatusOutput'];
	let tunnel: Tunnel | undefined = $state();
	let loadError = $state('');
	let asking = $state(false);
	let createDialog: Dialog | undefined = $state();
	let removeDialog: Dialog | undefined = $state();
	let token = $state('');
	let zone = $state('');
	/** The server asks for a zone only when the stored ones are in several accounts. */
	let askZone = $state(false);
	let accept = $state(false);
	let tokenErr = $state('');
	let acceptErr = $state('');
	let tokenEl: HTMLInputElement | undefined = $state();
	let error = $state('');
	let busy = $state(false);
	/** What the last create or remove left to do; it stays until the next one. */
	let problem = $state('');
	let leftover: string[] = $state([]);
	let ctrl: AbortController | undefined;

	const input = () => (server ? { server } : {});
	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		asking = true;
		try {
			const out = await runAction<Tunnel>('tunnel.status', input(), c.signal);
			if (c !== ctrl) return;
			tunnel = out;
			loadError = '';
			if (announce) onsay(out.exists ? `Tunnel of ${where}: ${tunnelStatus(out.status)}.` : `${where} has no tunnel.`);
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		} finally {
			if (c === ctrl) asking = false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	function reset() {
		token = zone = '';
		accept = false;
		tokenErr = acceptErr = error = '';
	}
	function openCreate() {
		reset();
		askZone = false;
		createDialog?.open();
	}
	function openRemove() {
		reset();
		removeDialog?.open();
	}

	async function dialogFail(e: unknown) {
		if (e instanceof Cancelled) return void (error = 'Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		error = e.code === 'network' ? unknownOutcome('close this and look at the tunnel before trying again') : mutationMessage(e);
		if (e.code === 'network') void load();
	}

	async function create(ev: SubmitEvent) {
		ev.preventDefault();
		if (busy) return;
		error = '';
		tokenErr = token.trim() ? '' : 'Enter the account token.';
		acceptErr = accept ? '' : 'Accept the warning, or cancel.';
		if (tokenErr || acceptErr) {
			await tick();
			if (tokenErr) tokenEl?.focus();
			else document.getElementById('tun-accept')?.focus();
			return;
		}
		busy = true;
		try {
			const out = await withStepUp(
				() => runAction<Schemas['TunnelCreateOutput']>('tunnel.create', { ...input(), accept: true, account_token: token.trim(), ...(zone.trim() ? { zone: zone.trim().toLowerCase() } : {}) }, giveUpAfter(90_000)),
				`to create a tunnel for ${where}`,
				'Create the tunnel'
			);
			createDialog?.close();
			problem = out.problem ?? '';
			leftover = out.leftover;
			tunnel = out.tunnel;
			onsay(problem ? `The tunnel of ${where} was created, but not everything is done: see below.` : `The tunnel of ${where} was created.`);
			void load();
		} catch (e) {
			if (e instanceof ApiError && /several Cloudflare accounts/.test(e.message)) askZone = true;
			await dialogFail(e);
		} finally {
			busy = false;
		}
	}

	/** What the daily run does, now: start a tunnel that is not up, or finish a removal. */
	async function retry() {
		if (busy) return;
		busy = true;
		error = '';
		onsay(`Trying again for the tunnel of ${where}…`);
		try {
			const out = await runAction<Schemas['TunnelRetryOutput']>('tunnel.retry', input(), giveUpAfter(90_000));
			problem = out.problem ?? '';
			tunnel = out.tunnel;
			onsay(problem ? `Tried again for the tunnel of ${where}: it still does not work, see below.` : `Tried again. Tunnel of ${where}: ${tunnelStatus(out.tunnel.status)}.`);
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			onsay(e.code === 'network' ? unknownOutcome('ask about the tunnel before trying again') : mutationMessage(e));
			if (e.code === 'network') void load();
		} finally {
			busy = false;
		}
	}

	async function remove(ev: SubmitEvent) {
		ev.preventDefault();
		if (busy) return;
		error = '';
		busy = true;
		try {
			const out = await withStepUp(
				() => runAction<Schemas['TunnelRemoveOutput']>('tunnel.remove', { ...input(), ...(token.trim() ? { account_token: token.trim() } : {}) }, giveUpAfter(90_000)),
				`to remove the tunnel of ${where}`,
				'Remove the tunnel'
			);
			removeDialog?.close();
			problem = out.problem ?? '';
			leftover = out.left;
			onsay(problem || leftover.length ? `Removing the tunnel of ${where}: not everything is done, see below.` : `The tunnel of ${where} is being removed.`);
			void load();
		} catch (e) {
			await dialogFail(e);
		} finally {
			busy = false;
		}
	}
</script>

{#if !tunnel}
	{#if loadError}
		<p class="note"><StatusIcon name="warn" /> The tunnel could not be asked about. {loadError}</p>
		<div class="actions"><button type="button" onclick={() => load(true)}>Ask again<span class="sr"> about the tunnel</span></button></div>
	{:else}
		<p class="note">Asking about the tunnel…</p>
	{/if}
{:else}
	<div class="tunnel" data-testid="tunnel">
		{#if problem}<p class="problem"><StatusIcon name="warn" /> {problem}</p>{/if}
		{#if leftover.length}
			<div class="problem">
				<p>These tunnels are still listed in your Cloudflare account. Delete them there if nothing else uses them:</p>
				<ul>{#each leftover as n (n)}<li>{n}</li>{/each}</ul>
			</div>
		{/if}
		{#if !tunnel.exists}
			<p>No tunnel. With a Cloudflare tunnel, visitors reach apps on {where} without any port open to the internet.</p>
			<div class="actions"><button type="button" onclick={openCreate}>Create a tunnel<span class="sr"> for {where}</span></button></div>
		{:else}
			<dl class="kv">
				<dt>Connection</dt>
				<dd><StatusIcon name={tunnel.status === 'connected' ? 'ok' : 'warn'} /> {tunnelStatus(tunnel.status)}{#if tunnel.reason}<span class="sl">{tunnel.reason}</span>{/if}</dd>
				<dt>State</dt>
				<dd>{tunnelState(tunnel.state)}</dd>
				<dt>Name at Cloudflare</dt>
				<dd>{tunnel.name ?? 'Not known'}</dd>
				<dt>cloudflared</dt>
				<dd>{tunnel.version ?? 'Version not known'}</dd>
				<dt>Memory</dt>
				<dd>Not measured</dd>
				<dt>Domains through it</dt>
				<dd>{tunnel.domains.length ? tunnel.domains.join(', ') : 'None yet. A domain is moved into the tunnel on its own page.'}</dd>
			</dl>
			<div class="actions">
				{#if tunnel.state === 'removing' || (tunnel.state === 'on' && tunnel.status !== 'connected')}
					<button type="button" onclick={retry} aria-disabled={busy ? 'true' : undefined}>{tunnel.state === 'removing' ? 'Try to finish the removal' : 'Try to start it again'}</button>
				{/if}
				<button type="button" onclick={() => load(true)} aria-disabled={asking ? 'true' : undefined}>Ask again<span class="sr"> about the tunnel</span></button>
				{#if tunnel.state !== 'removing'}<button type="button" onclick={openRemove}>Remove the tunnel<span class="sr"> of {where}</span></button>{/if}
			</div>
		{/if}
		{#if loadError}<p class="note"><StatusIcon name="warn" /> Could not ask again, so this may be out of date. {loadError}</p>{/if}
		<p><a href={TUNNEL_GUIDE} target="_blank" rel="noreferrer">Close the tunnel's way into your network with firewall rules (opens in a new tab)</a></p>
	</div>
{/if}

<Dialog bind:this={createDialog} title="Create a tunnel for {where}" dismissable={!busy} onclose={() => (token = '')} wide>
	<form novalidate onsubmit={create} aria-busy={busy} data-hold={busy}>
		<p><StatusIcon name="warn" /> <strong>{tunnel?.warning}</strong></p>
		<p><a href={TUNNEL_GUIDE} target="_blank" rel="noreferrer">The firewall rules that limit this (opens in a new tab)</a></p>
		<Field id="tun-token" label="Cloudflare account token" type="password" noManager bind:value={token} bind:el={tokenEl} error={tokenErr} hint="A second token with Account: Cloudflare Tunnel Edit. Used once and not stored." />
		{#if askZone}
			<Field id="tun-zone" label="Zone" bind:value={zone} autocomplete="off" hint="The tunnel is made in the account of this zone." />
		{/if}
		<label class="chk"><input type="checkbox" id="tun-accept" bind:checked={accept} aria-invalid={acceptErr ? 'true' : undefined} aria-describedby={acceptErr ? 'tun-accept-error' : undefined} /><span>I have read the warning and accept it</span></label>
		{#if acceptErr}<p id="tun-accept-error" class="error">{acceptErr}</p>{/if}
		<p role="alert" class="error">{error}</p>
		<p role="status" class="sr">{busy ? 'Asking Cloudflare…' : ''}</p>
		<div class="actions">
			<button type="button" onclick={() => createDialog?.close()} disabled={busy}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Creating…' : 'Create the tunnel'}</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={removeDialog} title="Remove the tunnel of {where}?" dismissable={!busy} onclose={() => (token = '')} wide>
	<form novalidate onsubmit={remove} aria-busy={busy} data-hold={busy}>
		<p>The server stops cloudflared and ServerDock forgets the tunnel. It is refused while domains go through it.</p>
		<p><StatusIcon name="warn" /> <strong>{tunnel?.remove_warning}</strong></p>
		<Field id="tun-rm-token" label="Cloudflare account token (optional)" type="password" noManager bind:value={token} hint="Given again, the tunnel is also deleted at Cloudflare. Used once and not stored. Left empty, it stays listed in your account." />
		<p role="alert" class="error">{error}</p>
		<p role="status" class="sr">{busy ? 'Asking Cloudflare…' : ''}</p>
		<div class="actions">
			<button type="button" onclick={() => removeDialog?.close()} disabled={busy}>Cancel</button>
			<button type="submit" class="danger-confirm" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Removing…' : 'Remove the tunnel'}</button>
		</div>
	</form>
</Dialog>

<style>
	.tunnel,
	.problem {
		max-width: 44rem;
		overflow-wrap: anywhere;
	}
	.problem {
		font-weight: 600;
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
		flex: none;
	}
</style>
