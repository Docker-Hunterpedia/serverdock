<script lang="ts">
	// The server's firewall (plan 0050): on or off, who may use SSH and what the internet reaches. A change waits for Keep
	// and goes back by itself; what is not known is said to be not known.
	import { onDestroy, tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import UfwTakeover from '../../../../../lib/host/UfwTakeover.svelte';
	import HostRun from '../../../../../lib/host/HostRun.svelte';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { addressList, closing, keepChange, portName, portWords, readFirewall, ruleLines, type Firewall, type FwPort, type FwSet } from '../../../../../lib/host/firewall';
	import { followJob } from '../../../../../lib/host/jobs';
	import { ApiError, runAction } from '../../../../../lib/api';
	import { loadErrorMessage, mutationMessage } from '../../../../../lib/services';

	let run: HostRun | undefined = $state();
	let f: Firewall | undefined = $state();
	let error = $state('');
	let said = $state('');
	let announce = $state('');
	let left = $state(0);
	let busy = $state(false);
	let ssh = $state('everybody');
	let addresses = $state('');
	let sshError = $state('');
	let keepButton: HTMLButtonElement | undefined = $state();
	let edited = false;
	const ctrl = new AbortController();
	let tickTimer: ReturnType<typeof setInterval> | undefined;
	onDestroy(() => {
		ctrl.abort();
		clearInterval(tickTimer);
	});

	const waiting = $derived(f?.state === 'waiting');
	const on = $derived(f?.state === 'on');
	const clock = $derived(`${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}`);
	// Why the switch is inactive, "" when it is not.
	const stuck = $derived.by(() => {
		if (!f) return 'Reading…';
		if (f.state === 'console_off' || f.state === 'unknown') return 'Not possible now.';
		if (!f.on && f.blocker) return 'Not possible now.';
		return '';
	});
	const STATE: Record<string, [string, string, string]> = {
		on: ['ok', 'On', 'Only the ports listed below get in.'],
		off: ['warn', 'Off', 'Every open port can be reached from the internet.'],
		waiting: ['warn', 'Waiting', 'A change is in place and waits for Keep.'],
		removed: ['error', 'Gone', 'The firewall should be on, and its rules are gone. Something on the server removed them.'],
		not_loaded: ['error', 'Not loaded', 'The firewall should be on, and its rules were not loaded at boot.'],
		restore_failed: ['error', 'Off', 'The old rules could not be loaded; the firewall is off.'],
		console_off: ['warn', 'Off', 'Turned off at the server. Only the server allows it again: sudo serverdock firewall enable'],
		unknown: ['info', 'Unknown', 'The server could not say whether the firewall is on.']
	};
	const shown = $derived(STATE[f?.state ?? 'unknown'] ?? STATE.unknown);

	async function load(quiet = false) {
		try {
			const r = await readFirewall(ctrl.signal);
			if (ctrl.signal.aborted) return;
			f = r;
			error = '';
			if (!edited) {
				ssh = r.ssh;
				addresses = r.addresses.join(', ') || (r.address ?? '');
			}
			countdown(r.state === 'waiting' ? (r.seconds_left ?? 0) : 0);
		} catch (e) {
			if (ctrl.signal.aborted) return;
			if (!quiet) error = (await loadErrorMessage(e)) ?? '';
			// Nothing answers while a change waits: the person may be locked out, and it goes back.
		}
	}
	function countdown(seconds: number) {
		clearInterval(tickTimer);
		tickTimer = undefined;
		left = seconds;
		if (!waiting) return;
		let n = 0;
		tickTimer = setInterval(() => {
			left = Math.max(0, left - 1);
			if (left === 30 || left === 10) announce = `${left} seconds left to keep the change.`;
			if (!busy && (++n % 5 === 0 || left === 0)) void load(true).then(() => !waiting && !said && (said = 'The change was not kept. The old rules are back.'));
		}, 1000);
	}
	let first = true;
	$effect(() => {
		if (srv.jobs?.state !== 'on' || !first) return;
		first = false;
		void load();
	});

	async function applied(ok: boolean, next: FwSet) {
		edited = false;
		await load();
		if (ok && next.on && waiting) {
			run?.close();
			announce = 'Keep this change? It goes back by itself in 60 seconds.';
			await tick();
			keepButton?.focus();
		}
	}
	function change(title: string, confirm: string, happens: string, next: FwSet, lines = ruleLines(f!, next), warnings: string[] = []) {
		if (!f || waiting) return;
		said = '';
		void run?.ask({
			title,
			happens,
			keeps: next.on ? 'If you do not press Keep within 60 seconds, the old rules come back by themselves.' : undefined,
			lines,
			warnings,
			confirm,
			code: 'recent',
			doing: title.replace('?', ''),
			steps: [{ label: next.on ? 'Applying the rules and checking that they are in place' : 'Saving the choice', go: async () => ({ follow: followJob((await runAction<{ job: number }>('host.firewall_set', { ...next })).job) }) }],
			done: next.on ? 'Applied. Press Keep, or it goes back by itself.' : f.on ? 'The firewall is off.' : 'Saved.',
			failed: 'The rules were not changed.',
			onend: (ok) => void applied(ok, next)
		});
	}
	const current = (over: Partial<FwSet> = {}): FwSet => ({ on: f!.on, ssh: f!.ssh, addresses: f!.addresses, keep: f!.keep, ...over });
	const warnLocal = (next: FwSet) => {
		const out = f!.address ? [] : ['ServerDock cannot see your address (a tunnel or Cloudflare is in between). Keep then proves your browser only, not SSH.'];
		if (next.ssh === 'these' && next.addresses.every((a) => !a.includes(':'))) out.push('The list has IPv4 addresses only, so SSH over IPv6 is closed.');
		return out;
	};

	function power() {
		if (!f || stuck || waiting) return;
		const turnOn = !f.on;
		const next = current({ on: turnOn });
		const closes = turnOn ? closing(f, next.keep).map((p) => `${portName(p)} (${portWords(p).title})`) : [];
		const warnings = turnOn ? warnLocal(next) : [];
		if (closes.length) warnings.unshift(`This closes ${closes.join(', ')}.`);
		if (turnOn && f.needs_nft) warnings.push('The package nftables is installed first.');
		change(`Turn the firewall ${turnOn ? 'on' : 'off'} on this server?`, `Turn firewall ${turnOn ? 'on' : 'off'}`,
			turnOn ? 'Only the ports below can be reached from the internet.' : 'Every open port can be reached from the internet. This does not wait for Keep.', next, ruleLines(f, next), warnings);
	}
	async function saveSsh(e: SubmitEvent) {
		e.preventDefault();
		sshError = '';
		if (!f || waiting) return;
		const list = addressList(addresses);
		if (ssh === 'these' && !list.length) {
			sshError = 'Give at least one address.';
			await tick();
			document.getElementById('fw-addr')?.focus();
			return;
		}
		const next = current({ ssh, addresses: list });
		change('Change who may use SSH?', 'Change SSH access', ssh === 'everybody' ? 'Every address may try to sign in.' : 'Only the addresses below may sign in with SSH. Open sessions go on.', next,
			f.on ? ruleLines(f, next) : [], f.on ? warnLocal(next) : []);
	}
	function keepOpen(p: FwPort, open: boolean) {
		const name = portName(p);
		const keep = open ? [...f!.keep.filter((k) => k !== name), name] : f!.keep.filter((k) => k !== name);
		change(`${open ? 'Keep port' : 'Close port'} ${p.port}?`, `${open ? 'Keep open' : 'Close'} port ${p.port}`,
			open ? `${portWords(p).title} stays reachable from the internet, also for whatever listens there later.` : 'The firewall no longer lets anybody from outside reach it. The program keeps running.', current({ keep }));
	}
	// A port of an app is ServerDock's own: closing it removes the forward, with the app's own action.
	function closeApp(p: FwPort) {
		const a = p.app!;
		const [close, happens]: [() => Promise<unknown>, string] = a.database
			? [() => runAction('databases.close_access', { service: a.service }), `${a.service} is no longer reachable from outside. Open connections are cut.`]
			: a.web
				? [() => runAction('services.set_public_port', { service: a.service, clear: true }), `${a.service} no longer answers on port ${p.port}. Its domains go on.`]
				: [() => runAction('ports.close', { service: a.service, proto: p.proto as 'tcp', public_port: p.port }), `${a.service} no longer answers on port ${p.port}. Open connections are cut.`];
		void run?.ask({
			title: `Close port ${p.port} of ${a.service}?`,
			happens,
			keeps: 'The app is not restarted. Open the port again from the app.',
			confirm: `Close port ${p.port}`,
			doing: `Closing port ${p.port}`,
			steps: [{ label: 'Closing the port', go: async () => void (await close()) }],
			done: 'The port is closed.',
			failed: 'The port was not closed.',
			onend: () => void load()
		});
	}

	async function keep() {
		if (busy || !f?.change_id) return;
		busy = true;
		error = '';
		said = 'Keeping the change…';
		try {
			const msg = await keepChange(f.change_id, () => left > 0);
			said = msg || 'The change is kept.';
		} catch (e) {
			said = '';
			if (!(e instanceof ApiError)) throw e;
			error = `Not kept: ${mutationMessage(e)}`;
		} finally {
			busy = false;
			await load(true);
		}
	}
	async function goBack() {
		if (busy || !f?.change_id) return;
		busy = true;
		error = '';
		said = 'Going back…';
		try {
			await runAction('host.firewall_back', { id: f.change_id });
			said = 'The old rules are back.';
		} catch (e) {
			said = '';
			if (!(e instanceof ApiError)) throw e;
			error = mutationMessage(e);
		} finally {
			busy = false;
			await load(true);
		}
	}
	const REACH: Record<string, [string, string]> = { open: ['●', 'Open'], limited: ['◐', 'Limited'], closed: ['○', 'Closed'] };
</script>

<svelte:head><title>Firewall · This server · ServerDock</title></svelte:head>

<JobsGate>
	<HostRun bind:this={run} />
	{#if waiting}
		<div class="keep" role="group" aria-label="Keep this change" data-testid="fw-keep">
			<p><StatusIcon name="warn" /> <b>Keep this change?</b> <span>It goes back by itself in <span class="clock">{clock}</span></span></p>
			<div class="btns">
				{#if f?.can_keep}<button type="button" class="primary" bind:this={keepButton} onclick={keep} aria-disabled={busy ? 'true' : undefined}>Keep</button>{/if}
				<button type="button" onclick={goBack} aria-disabled={busy ? 'true' : undefined}>Go back</button>
			</div>
			{#if f && !f.can_keep}<p class="full">Only the session that made the change can keep it.</p>{/if}
		</div>
	{/if}
	<p class="said" role="status">{#if said}<StatusIcon name="info" /> {said}{/if}</p>
	<p class="sr" role="status">{announce}</p>
	<div role="alert">{#if error}<p class="note"><StatusIcon name="error" /> {error} <button type="button" onclick={() => void load()}>Try again</button></p>{/if}</div>

	<div class="stack">
		<Card id="fw" title="Firewall" landmark={false} testid="fw-state">
			{#if f}
				<div class="textrow">
					<p class="state"><Badge icon={shown[0] as 'ok'} word={shown[1]} /> <span>{shown[2]}</span></p>
					<button type="button" class={on || waiting || stuck ? '' : 'primary'} onclick={power} aria-disabled={waiting || stuck ? 'true' : undefined} aria-describedby={stuck ? 'fw-why' : undefined}>Turn firewall {f.on ? 'off' : f.state === 'removed' || f.state === 'not_loaded' ? 'on again' : 'on'}</button>
				</div>
				{#if stuck}<p class="hint" id="fw-why">{stuck}</p>{/if}
				{#each f.warnings as w (w)}<p class="honest"><StatusIcon name="warn" /> {w}</p>{/each}
			{:else}<p class="note">{error ? 'The firewall is unknown.' : 'Reading…'}</p>{/if}
		</Card>
	</div>

	{#if f}
		{#if f.ufw && !waiting}<UfwTakeover ufw={f.ufw} firewall={f} onask={change} />{/if}
		<div class="duo">
			<Card id="reach" title="What can be reached from the internet" landmark={false} testid="fw-ports">
				{#if f.ports.length}
					<ul class="ports" role="list">
						{#each f.ports as p (portName(p))}
							{const w = $derived(portWords(p))}
							<li>
								<code>{p.port}</code>
								<span class="who">{w.title}<span class="small">{[p.proto === 'udp' ? 'UDP' : '', w.detail, p.owner === 'ssh' && f.on && f.ssh === 'these' ? 'These addresses only' : '', p.one_address ? 'Listens on one address, let in on every address' : ''].filter(Boolean).join(' · ')}</span></span>
								<Badge symbol={REACH[p.reach]?.[0] ?? '?'} word={REACH[p.reach]?.[1] ?? 'Unknown'} />
								{#if !waiting && (p.app || p.owner === 'other')}
									<div class="choices">
										{#if p.app}<button type="button" onclick={() => closeApp(p)}>Close<span class="sr"> port {p.port}</span></button>
										{:else if p.kept}<button type="button" onclick={() => keepOpen(p, false)}>Close<span class="sr"> port {p.port}</span></button>
										{:else}<button type="button" onclick={() => keepOpen(p, true)}>Keep open<span class="sr"> port {p.port}</span></button>{/if}
									</div>
								{/if}
							</li>
						{/each}
					</ul>
				{:else}<p class="note">{f.state === 'unknown' || f.blocker === 'firewall_scan' ? 'What listens is not known.' : 'Nothing listens for the internet.'}</p>{/if}
				{#if f.docker.length}
					<h3>Published by Docker</h3>
					<ul class="ports" role="list">
						{#each f.docker as d (`${d.container} ${d.proto}/${d.port}`)}<li><code>{d.port}</code><span class="who">{d.container}<span class="small">{d.proto === 'udp' ? 'UDP · ' : ''}Change it where the container was started</span></span><Badge symbol="●" word="Open" /></li>{/each}
					</ul>
				{/if}
				<p class="honest"><StatusIcon name="info" /> Containers that publish a port through Docker do not pass this firewall. ServerDock did not make them; change them where they were started. Your provider may have a firewall of its own.</p>
			</Card>

			<Card id="ssh" title="Who may use SSH" landmark={false} testid="fw-ssh">
				<form onsubmit={saveSsh} novalidate>
					<fieldset>
						<legend class="sr">Who may use SSH</legend>
						<label class="radio"><input type="radio" bind:group={ssh} value="everybody" onchange={() => (edited = true)} /> Everybody</label>
						<label class="radio"><input type="radio" bind:group={ssh} value="these" onchange={() => (edited = true)} /> These addresses only</label>
					</fieldset>
					{#if ssh === 'these'}
						<div class="field">
							<label for="fw-addr">Addresses</label>
							<input id="fw-addr" bind:value={addresses} oninput={() => (edited = true)} autocomplete="off" spellcheck="false" aria-invalid={sshError ? 'true' : undefined} aria-describedby="fw-addr-hint" />
							<p class={sshError ? 'error' : 'hint'} id="fw-addr-hint">{sshError || `Separate them with commas. ${f.address ? `You are connected from ${f.address}.` : 'ServerDock cannot see your address.'}`}</p>
						</div>
					{/if}
					{#if !f.on}<p class="hint">This starts to apply when the firewall is on.</p>{/if}
					<button type="submit" aria-disabled={waiting || f.state === 'unknown' || f.state === 'console_off' ? 'true' : undefined}>Save</button>
				</form>
			</Card>
		</div>
	{/if}
</JobsGate>

<style>
	.keep {
		position: sticky;
		top: calc(var(--bar-height) + 0.5rem);
		z-index: 6;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.keep p {
		margin: 0;
	}
	.full {
		flex-basis: 100%;
	}
	.clock {
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}
	.btns {
		display: flex;
		gap: 0.5rem;
	}
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.state {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem;
		margin: 0;
	}
	h3 {
		margin: 1rem 0 0;
		font-size: 0.875rem;
	}
	.ports {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.ports li {
		display: grid;
		grid-template-columns: 3.25rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.25rem 0.75rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	.who {
		overflow-wrap: anywhere;
	}
	.small {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
	.choices {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		grid-column: 2 / -1;
	}
	.honest {
		display: flex;
		gap: 0.5rem;
		margin: 0.875rem 0 0;
		color: var(--muted);
	}
	fieldset {
		margin: 0;
		padding: 0;
		border: 0;
	}
	.radio {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
	}
	.radio input {
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
	form .field {
		margin: 0.5rem 0 1rem;
	}
	form > button {
		margin-top: 0.5rem;
	}
</style>
