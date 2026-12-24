<script lang="ts">
	// How visitors reach a domain: directly or through the server's Cloudflare tunnel, and a move between the two (plan 0041,
	// 41-E4). A move stays open until the new way answers, so the card says what happens now, what still waits and why, and
	// what the person can do. Nothing is called finished before the server said so.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError, giveUpAfter, runAction, withStepUp } from './api';
	import { DEEP_NAME, deepName, moveText, type Schemas } from './dns';
	import type { Domain, DomainChange } from './domains';
	import StatusIcon from './StatusIcon.svelte';

	type Ask = { title: string; lines: string[]; warnings?: string[]; confirm: string };
	type Props = {
		domain: Domain;
		/** An enrolled server's name; empty: this one. */
		server: string;
		/** `move_problem` of the last Check DNS. */
		problem?: string;
		ask: (spec: Ask) => Promise<boolean>;
		/** Said, and focused, because the button that asked may be gone. */
		onsay: (text: string) => Promise<void> | void;
		/** Said without moving focus: after Cancel it stays on the button that asked. */
		onnote: (text: string) => Promise<void> | void;
		onfail: (e: unknown) => Promise<void> | void;
		onchanged: () => Promise<unknown>;
		onwarnings: (list: string[]) => void;
	};
	let { domain, server, problem = '', ask, onsay, onnote, onfail, onchanged, onwarnings }: Props = $props();

	const name = $derived(domain.name);
	const via = $derived(domain.via ?? '');
	const to = $derived(domain.via_to ?? '');
	const moving = $derived(via === 'moving');
	/** The server has a tunnel that is wanted running; undefined until it says, or if it does not. */
	let hasTunnel: boolean | undefined = $state();
	let askFailed = $state(false);
	let busy = $state(false);
	/** Why the last step left the move waiting, in the server's words. */
	let waits = $state('');
	const why = $derived(waits || problem);
	const ctrl = new AbortController();
	onMount(async () => {
		try {
			const t = await runAction<Schemas['TunnelStatusOutput']>('tunnel.status', server ? { server } : {}, ctrl.signal);
			hasTunnel = t.exists && t.state === 'on';
		} catch {
			// No move into the tunnel is offered then, and the card says that it is not known.
			askFailed = true;
		}
	});
	onDestroy(() => ctrl.abort());

	type Options = { switch_now?: boolean; finish?: boolean };
	async function move(target: 'tunnel' | 'direct', opts: Options, spec?: Ask, deep = false) {
		if (busy) return;
		if (spec && !(await ask(spec))) return void (await onnote('Cancelled. Nothing was changed.'));
		busy = true;
		onwarnings([]);
		await onsay(`Asking ServerDock and Cloudflare about ${name}…`);
		try {
			const out = await withStepUp(
				() => runAction<DomainChange & Pick<Schemas['DomainsSetViaOutput'], 'record_result' | 'warnings'>>('domains.set_via', { name, via: target, ...opts, ...(deep ? { accept_deep_name: true } : {}) }, giveUpAfter(90_000)),
				`to change how visitors reach ${name}`,
				'Confirm'
			);
			const rr = out.record_result;
			waits = rr && !rr.done ? moveText(rr.message ?? '') : '';
			onwarnings([...(out.warnings ?? []), ...(!out.applied && out.notice ? [out.notice] : [])]);
			await onchanged();
			await onsay(waits ? `Not finished for ${name}: see what still waits.` : rr?.message || `${name} is reached ${target === 'tunnel' ? 'through the tunnel' : 'directly'}.`);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') await onchanged();
			await onfail(e);
		} finally {
			busy = false;
		}
	}

	const code = 'You will be asked for a fresh code from your authenticator app.';
	const deep = $derived(!!domain.zone && deepName(name, domain.zone));
	const intoTunnel = () =>
		move(
			'tunnel',
			{},
			{
				title: `Move ${name} into the tunnel?`,
				lines: [
					`ServerDock first serves ${name} both ways, then replaces its DNS record with one that points at the tunnel. A short gap is possible, because not every resolver sees the change at once.`,
					'The direct way is closed only once DNS answers the new way. Until then the move waits, and this page says why.',
					code
				],
				warnings: deep ? [`${DEEP_NAME} By going on you accept that.`] : [],
				confirm: deep ? 'Move and accept the warning' : 'Move into the tunnel'
			},
			deep
		);
	const toDirect = () =>
		move(
			'direct',
			{},
			{
				title: `Move ${name} to a direct record?`,
				lines: [
					`ServerDock first serves ${name} both ways, then replaces its record with one that points at the server's address. The server's ports 80 and 443 must be open.`,
					'If the certificate can only be ordered once the record points at the server, ServerDock waits and offers “Switch now”.',
					code
				],
				confirm: 'Move to direct'
			}
		);
	const switchNow = () =>
		move(
			'direct',
			{ switch_now: true },
			{
				title: `Switch ${name} now?`,
				lines: [code],
				warnings: ['The site may be unreachable for a while: the record changes before there is a certificate, and visitors see a certificate error until there is one.'],
				confirm: 'Switch now'
			}
		);
	const finish = (target: 'tunnel' | 'direct') =>
		move(
			target,
			{ finish: true },
			{
				title: `Finish the move of ${name} now?`,
				lines: ['The old way is closed now, without waiting for DNS to answer the new one. Visitors whose resolver still has the old answer cannot reach the site until it learns the new one.', code],
				confirm: 'Finish now'
			}
		);
	const closeAnyway = () =>
		move(
			'tunnel',
			{ finish: true, switch_now: true },
			{
				title: `Close the direct way of ${name} although the tunnel is down?`,
				lines: [code],
				warnings: [`${name} is not reachable until the tunnel is connected again.`],
				confirm: 'Close the direct way anyway'
			}
		);
</script>

<div class="route">
	{#if moving}
		<p><StatusIcon name="info" /> <strong>{to === 'tunnel' ? 'Moving into the tunnel' : 'Moving to a direct record'}.</strong> Not finished.</p>
		<p>Now: ServerDock keeps both ways open for {name}.</p>
		<p data-testid="move-waits">{why ? `Still waiting: ${moveText(why)}` : 'To see what still waits, press Check again under DNS.'}</p>
		<p>You can try again, finish now, or turn back.</p>
		<div class="actions">
			<button type="button" onclick={() => move(to === 'tunnel' ? 'tunnel' : 'direct', {})} aria-disabled={busy ? 'true' : undefined}>Try again</button>
			{#if to === 'direct'}<button type="button" onclick={switchNow} aria-disabled={busy ? 'true' : undefined}>Switch now</button>{/if}
			<button type="button" onclick={() => finish(to === 'tunnel' ? 'tunnel' : 'direct')} aria-disabled={busy ? 'true' : undefined}>Finish now</button>
			{#if to === 'tunnel' && why.includes('anyway')}<button type="button" onclick={closeAnyway} aria-disabled={busy ? 'true' : undefined}>Close the direct way anyway</button>{/if}
			<button type="button" onclick={() => (to === 'tunnel' ? toDirect() : intoTunnel())} aria-disabled={busy ? 'true' : undefined}>Turn back</button>
		</div>
	{:else if via === 'tunnel'}
		<p>Visitors reach {name} through the server's Cloudflare tunnel.</p>
		{#if why}
			<p data-testid="move-waits"><StatusIcon name="warn" /> {moveText(why)}</p>
			<div class="actions"><button type="button" onclick={() => move('tunnel', {})} aria-disabled={busy ? 'true' : undefined}>Update the record now</button></div>
		{/if}
		<div class="actions"><button type="button" onclick={toDirect} aria-disabled={busy ? 'true' : undefined}>Move to a direct record</button></div>
	{:else}
		<p>Visitors reach {name} directly, at the server's address.</p>
		{#if waits}<p data-testid="move-waits"><StatusIcon name="warn" /> {waits}</p>{/if}
		{#if hasTunnel === undefined}
			<p class="hint">{askFailed ? 'Whether this server has a tunnel is not known, so no move into one is offered. Reload the page to ask again.' : 'Asking whether this server has a tunnel…'}</p>
		{:else if hasTunnel && domain.zone}
			<div class="actions"><button type="button" onclick={intoTunnel} aria-disabled={busy ? 'true' : undefined}>Move into the tunnel</button></div>
		{:else}
			<p class="hint">{hasTunnel ? 'To move it into the tunnel, store the Cloudflare zone of this name in Settings › DNS.' : `To send visitors through a Cloudflare tunnel, create one on the server's page first.`}</p>
		{/if}
	{/if}
</div>

<style>
	.route {
		overflow-wrap: anywhere;
	}
	.route :global(button) {
		min-width: 0;
		overflow-wrap: anywhere;
	}
</style>
