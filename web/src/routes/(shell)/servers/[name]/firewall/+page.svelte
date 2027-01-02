<script lang="ts">
	// The server's firewall (plan 0050): on or off, who may use SSH and what the internet reaches. A change waits for Keep
	// and goes back by itself; what is not known is said to be not known.
	import { onDestroy, tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import UfwTakeover from '../../../../../lib/host/UfwTakeover.svelte';
	import HostRun from '../../../../../lib/host/HostRun.svelte';
	import KeepBar from '../../../../../lib/host/KeepBar.svelte';
	import { KEPT, NOT_KNOWN_BACK, NOT_KNOWN_KEPT, WAIT_OVER, WENT_BACK } from '../../../../../lib/host/keep';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import { srv } from '../../../../../lib/host/current.svelte';
	import { addressList, closing, goBackFirewall, keepChange, portName, portWords, readFirewall, ruleLines, type Firewall, type FwPort, type FwSet } from '../../../../../lib/host/firewall';
	import { followJob } from '../../../../../lib/host/jobs';
	import { afterRunning } from '../../../../../lib/host/run.svelte';
	import { ApiError, runAction } from '../../../../../lib/api';
	import { loadErrorMessage, mutationMessage } from '../../../../../lib/services';

	let run: HostRun | undefined = $state();
	let f: Firewall | undefined = $state();
	// What a read said, and what Keep or Go back said: a later read does not wipe the second.
	let error = $state('');
	let actionError = $state('');
	let said = $state('');
	let busy = $state(false);
	let ssh = $state('everybody');
	let addresses = $state('');
	let sshError = $state('');
	let bar: KeepBar | undefined = $state();
	let edited = false;
	// The rules before the change that waits, "" when this page did not see them.
	let before = '';
	const ctrl = new AbortController();
	onDestroy(() => ctrl.abort());
	// Opened while a change goes on, after another tab: its end is read here, or the Keep bar would not appear.
	onDestroy(afterRunning(() => void load()));

	const waiting = $derived(f?.state === 'waiting');
	const on = $derived(f?.state === 'on');
	// Ours is off and another firewall is on: what gets in is that one's to say.
	const other = $derived(!!f && f.state === 'off' && (!!f.ufw || f.blocker === 'other'));
	const rules = (x: Firewall) => JSON.stringify([x.state, x.on, x.ssh, x.addresses, x.keep]);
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
		removed: ['error', 'Off: rules removed', 'The firewall should be on, and its rules are gone. Something on the server removed them.'],
		not_loaded: ['error', 'Not loaded', 'The firewall should be on, and its rules were not loaded at boot.'],
		restore_failed: ['error', 'Off', 'The old rules could not be loaded; the firewall is off.'],
		console_off: ['warn', 'Off', 'Turned off at the server. Only the server allows it again: sudo serverdock firewall enable'],
		unknown: ['info', 'Unknown', 'The server could not say whether the firewall is on.']
	};
	// ufw that could not be asked blocks too, and then another firewall is not known to be on.
	const unsure = $derived(!!f?.warnings.some((w) => w.startsWith('ufw could not be asked')));
	const shown = $derived(other ? (['warn', 'Off', `ServerDock’s firewall is off. ${unsure ? 'It is not known whether another firewall is on (see below).' : 'Another firewall is on (see below), so it decides what gets in.'}`] as const) : (STATE[f?.state ?? 'unknown'] ?? STATE.unknown));
	const host = $derived(srv.host?.hostname || 'this server');

	// One read at a time: a second asker waits for the first one's answer.
	let running: Promise<boolean> | undefined;
	/** Reads the state; false when there was no answer. */
	function load(quiet = false): Promise<boolean> {
		running ??= ask(quiet).finally(() => (running = undefined));
		return running;
	}
	async function ask(quiet: boolean): Promise<boolean> {
		try {
			const r = await readFirewall(ctrl.signal);
			if (ctrl.signal.aborted) return false;
			const waited = f?.state === 'waiting';
			f = r;
			error = '';
			if (!edited) {
				ssh = r.ssh;
				addresses = r.addresses.join(', ') || (r.address ?? '');
			}
			// A Keep that got no answer did arrive.
			if (actionError === NOT_KNOWN_KEPT && r.state === 'on' && before && rules(r) !== before) {
				actionError = '';
				said = KEPT;
			}
			// It ended by itself: "back" is said only when the old rules are seen.
			if (waited && r.state !== 'waiting' && !busy && !said) said = before && rules(r) === before ? WENT_BACK : WAIT_OVER;
			return true;
		} catch (e) {
			if (ctrl.signal.aborted) return false;
			if (!quiet) error = (await loadErrorMessage(e)) ?? '';
			// Nothing answers while a change waits: the person may be locked out, and it goes back.
			return false;
		}
	}
	let first = true;
	$effect(() => {
		if (srv.jobs?.state !== 'on' || !first) return;
		first = false;
		void load();
	});

	async function applied(ok: boolean, next: FwSet) {
		edited = false;
		let answered = await load();
		if (!answered && ok && next.on) {
			// The new rules may be what keeps the answer away.
			said = 'ServerDock is not answering. If you did not press Keep, the old rules come back by themselves.';
			for (let i = 0; i < 35 && !answered && !ctrl.signal.aborted; i++) {
				await new Promise((res) => setTimeout(res, 2000));
				answered = await load(true);
			}
			if (answered) said = waiting ? '' : rules(f!) === before ? WENT_BACK : WAIT_OVER;
		}
		// Seen only after its minute: there is nothing to keep, so the window must not ask for it.
		if (ok && next.on && answered && !waiting) {
			said ||= rules(f!) === before ? WENT_BACK : WAIT_OVER;
			run?.close();
		}
		if (ok && next.on && waiting) {
			run?.close();
			await bar?.focus();
		}
	}
	function change(title: string, confirm: string, happens: string, next: FwSet, lines = ruleLines(f!, next), warnings: string[] = []) {
		if (!f || waiting) return;
		said = '';
		actionError = '';
		before = rules(f);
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
			done: next.on ? 'Applied. Without Keep on the Firewall tab within 60 seconds, it goes back by itself.' : f.on ? 'The firewall is off.' : 'Saved.',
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
		if (!turnOn && f.ufw_off) warnings.push('ufw is off too and stays off. To have it again, run on the server: sudo ufw enable');
		change(`Turn the firewall ${turnOn ? 'on' : 'off'} on ${host}?`, `Turn firewall ${turnOn ? 'on' : 'off'}`,
			turnOn ? 'Only the ports below can be reached from the internet.' : 'Every open port can be reached from the internet. This does not wait for Keep.', next, ruleLines(f, next), warnings);
	}
	async function saveSsh(e: SubmitEvent) {
		e.preventDefault();
		sshError = '';
		if (!f || waiting || f.state === 'unknown' || f.state === 'console_off') return;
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
	const number = (p: FwPort) => (p.proto === 'udp' ? `${p.port} UDP` : `${p.port}`);
	function keepOpen(p: FwPort, open: boolean) {
		const name = portName(p);
		const keep = open ? [...f!.keep.filter((k) => k !== name), name] : f!.keep.filter((k) => k !== name);
		const n = number(p);
		const [title, confirm] = f!.on
			? open
				? [`Open port ${n}?`, `Open port ${n}`]
				: [`Close port ${n}?`, `Close port ${n}`]
			: open
				? [`Keep port ${n} open when the firewall is on?`, `Keep open when on`]
				: [`Do not keep port ${n} open when the firewall is on?`, `Do not keep open`];
		const happens = !f!.on
			? `The firewall is off, so port ${n} stays reachable now. This is used when you turn it on.`
			: open
				? `${portWords(p).title} stays reachable from the internet, also for whatever listens there later.`
				: 'The firewall no longer lets anybody from outside reach it. The program keeps running.';
		change(title, confirm, happens, current({ keep }));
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

	async function keep(stillWaiting: () => boolean) {
		if (busy || !f?.change_id) return;
		busy = true;
		actionError = '';
		said = 'Keeping the change…';
		try {
			const msg = await keepChange(f.change_id, ctrl.signal, stillWaiting);
			said = msg || KEPT;
		} catch (e) {
			said = '';
			if (!(e instanceof ApiError)) throw e;
			actionError = e.code === 'network' ? NOT_KNOWN_KEPT : `Not kept: ${mutationMessage(e)}`;
		} finally {
			// A read that started before this is not the answer to it.
			await running;
			await load(true);
			busy = false;
		}
	}
	async function goBack() {
		if (busy || !f?.change_id) return;
		busy = true;
		actionError = '';
		said = 'Going back…';
		try {
			await goBackFirewall(f.change_id, ctrl.signal);
			said = 'The old settings are back.';
		} catch (e) {
			said = '';
			if (!(e instanceof ApiError)) throw e;
			actionError = e.code === 'network' ? NOT_KNOWN_BACK : mutationMessage(e);
		} finally {
			// A read that started before this is not the answer to it.
			await running;
			await load(true);
			busy = false;
		}
	}
	const REACH: Record<string, [string, string]> = { open: ['●', 'Open'], limited: ['◐', 'Limited'], closed: ['○', 'Closed'] };
</script>

<svelte:head><title>Firewall · This server · ServerDock</title></svelte:head>

<JobsGate>
	<HostRun bind:this={run} />
	<KeepBar bind:this={bar} state={f ? { waiting, seconds: f.seconds_left ?? 0, canKeep: !!f.can_keep } : undefined} read={() => load(true)} change="The firewall’s new rules are in place." error={actionError} {busy} returnTo="fw-title" onkeep={keep} onback={goBack}>
		<p>First check that a new sign-in works: open a new terminal window on your computer and connect with SSH. Do not close the one that is open. If it does not work, press Go back.</p>
		<p>Keep is only on this tab. To try another page, open it in a new browser tab.</p>
		{#if f && !f.address}<p>ServerDock cannot see your address (a tunnel or Cloudflare is in between), so Keep proves your browser only, not SSH.</p>{/if}
	</KeepBar>
	<p class="said" role="status">{#if said}<StatusIcon name="info" /> {said}{/if}</p>
	<div role="alert">{#if error}<p class="note"><StatusIcon name="error" /> {error} <button type="button" onclick={() => void load()}>Try again</button></p>{/if}</div>

	<div class="stack">
		<Card id="fw" title="Firewall" landmark={false} testid="fw-state">
			<p class="hint">A port is a numbered door of the server.</p>
			{#if f}
				<div class="textrow">
					<p class="state"><Badge icon={shown[0] as 'ok'} word={shown[1]} /> <span>{shown[2]}</span></p>
					<button type="button" class={on || waiting || stuck ? '' : 'primary'} onclick={power} aria-disabled={waiting || stuck ? 'true' : undefined} aria-describedby={stuck ? 'fw-why fw-warnings' : undefined}>Turn firewall {f.on ? 'off' : f.state === 'removed' || f.state === 'not_loaded' ? 'on again' : 'on'}</button>
				</div>
				{#if stuck}<p class="hint" id="fw-why">{stuck}</p>{/if}
				<div id="fw-warnings">{#each f.warnings as w (w)}<p class="honest"><StatusIcon name="warn" /> {w}</p>{/each}</div>
			{:else}<p class="note">{error ? 'The firewall is unknown.' : 'Reading…'}</p>{/if}
		</Card>
	</div>

	{#if f}
		{#if f.ufw && !waiting}<UfwTakeover ufw={f.ufw} firewall={f} onask={change} />{/if}
		<div class="duo sides">
			<Card id="reach" title="What can be reached from the internet" landmark={false} testid="fw-ports">
				{#if f.ports.length}
					<ul class="ports" role="list">
						{#each f.ports as p (portName(p))}
							{const w = $derived(portWords(p))}
							<li>
								<code>{p.port}</code>
								<span class="who">{w.title}<span class="small">{[p.proto === 'udp' ? 'UDP' : '', w.detail, p.owner === 'ssh' && f.on && f.ssh === 'these' ? 'These addresses only' : '', p.one_address ? 'Listens on one address, let in on every address' : ''].filter(Boolean).join(' · ')}</span></span>
								<Badge symbol={other ? '?' : (REACH[p.reach]?.[0] ?? '?')} word={other ? 'Unknown' : (REACH[p.reach]?.[1] ?? 'Unknown')} />
								{#if !waiting && (p.app || p.owner === 'other')}
									<div class={['choices', { brief: p.app || (p.kept && f.on) }]}>
										{#if p.app}<button type="button" onclick={() => closeApp(p)}>Close<span class="sr"> port {number(p)}</span></button>
										{:else if p.kept}<button type="button" onclick={() => keepOpen(p, false)}>{f.on ? 'Close' : 'Do not keep open'}<span class="sr"> port {number(p)}</span></button>
										{:else}<button type="button" onclick={() => keepOpen(p, true)}>{f.on ? 'Keep open' : 'Keep open when on'}<span class="sr"> port {number(p)}</span></button>{/if}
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
					<button type="submit" aria-disabled={waiting || f.state === 'unknown' || f.state === 'console_off' ? 'true' : undefined} aria-describedby={f.state === 'unknown' || f.state === 'console_off' ? 'fw-warnings fw-title' : undefined}>Save</button>
				</form>
			</Card>
		</div>
	{/if}
</JobsGate>

<style>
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
	.ports li > :global(.badge) {
		justify-self: end;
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
	/* Room for it: the button stands in the row of its port. */
	@media (min-width: 72rem) {
		.sides {
			grid-template-columns: minmax(0, 1fr) 20rem;
		}
		.ports li {
			grid-template-columns: 3.25rem minmax(0, 1fr) 6rem 11rem;
		}
		.choices {
			grid-column: auto;
			justify-content: flex-end;
		}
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
	/* A phone: "Close" stands in the row of its port, beside the word for who gets in. */
	@media (max-width: 56.24rem) {
		.ports li:has(.brief) {
			grid-template-columns: 2.5rem minmax(0, 1fr) auto auto;
			gap: 0.25rem 0.5rem;
		}
		.choices.brief {
			grid-column: auto;
		}
	}
</style>
