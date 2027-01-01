<script lang="ts">
	// The networks of one project (plan 0053): what the project page's Networks tab shows. Read on load, after a change
	// and by Refresh; no polling. Only an administrator changes anything; a member sees and tests.
	import { onDestroy, onMount, tick } from 'svelte';
	import { actionCall, runAction, withStepUp, type ActionCall } from '../api';
	import Alerts from '../Alerts.svelte';
	import Badge from '../Badge.svelte';
	import Card from '../Card.svelte';
	import ConfirmReach from './ConfirmReach.svelte';
	import Dialog from '../Dialog.svelte';
	import Field from '../Field.svelte';
	import MenuButton from '../MenuButton.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import { isAdmin } from '../me.svelte';
	import { docUrl } from '../site';
	import { loadErrorMessage } from '../services';
	import { change, grouped, internet, list, readNetworks, saved, type Network, type ProjectNetworks, type Service, type TestResult } from './networks';
	import { CELL_WORD, reaches, verdict, type Member } from './reach';

	let { project }: { project: string } = $props();

	let data: ProjectNetworks | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmReach | undefined = $state();
	let ctrl: AbortController | undefined;
	/** When what is shown was read, and whether the last read failed. */
	let readAt = $state('');
	let stale = $state(false);
	let retry: HTMLButtonElement | undefined = $state();
	let yours: HTMLHeadingElement | undefined = $state();

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		result = undefined;
		try {
			const out = await readNetworks(project, c.signal);
			if (c !== ctrl) return false;
			[data, error, stale, readAt] = [out, null, false, new Date().toTimeString().slice(0, 5)];
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				[error, stale] = [msg, !!data];
				await tick();
				retry?.focus();
			}
			return false;
		} finally {
			if (c === ctrl) loading = false;
		}
	}
	async function refresh() {
		if (loading) return;
		status = 'Reading…';
		status = (await load()) ? `Read again at ${readAt}.` : '';
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	const services = $derived((data?.services ?? []).filter((s) => s.kind !== 'static'));
	const networks = $derived(data?.networks ?? []);
	const own = $derived(networks.filter((n) => !n.shared));
	const shared = $derived(networks.filter((n) => n.shared));
	const controls = $derived(isAdmin() && !!data && !data.unsupported);
	const pending = $derived(services.filter((s) => s.pending).map((s) => s.name));
	const here = (n: Network) => (n.members ?? []).filter((m) => m.project === project).map((m) => m.service);
	const there = (n: Network) => (n.members ?? []).filter((m) => m.project !== project);
	const named = (m: Member) => `${m.project}/${m.service}`;
	const unplaced = $derived(services.filter((s) => !own.some((n) => here(n).includes(s.name))).map((s) => s.name));
	const nets = $derived(networks.map((n) => ({ shared: n.shared, members: n.members ?? [] })));
	const reach = (a: string, b: string) => reaches({ project, service: a }, { project, service: b }, nets);
	const judged = (a: Service, b: Service) => verdict(reach(a.name, b.name), a, b, data?.doubt);
	/** The matrix, once: every row's cells and why each "not yet" or "not certain" is said. */
	const rows = $derived(services.map((a) => ({ a, cells: services.map((b) => ({ b, v: a.name === b.name ? undefined : judged(a, b) })) })));
	const reasons = $derived([...new Set(rows.flatMap((r) => r.cells.flatMap((c) => (c.v?.why ? [`${CELL_WORD[c.v.cell]}: ${c.v.why}`] : []))))]);
	const warnings = $derived(services.flatMap((s) => (s.warnings ?? []).map((w) => `${s.name}: ${w}`)));
	/** Who of another project reaches each service, over a shared network: the matrix is of this project only. */
	const others = $derived(services.flatMap((s) => {
		const from = (data?.elsewhere ?? []).filter((m) => reaches(m, { project, service: s.name }, nets)).map((m) => `${m.project}/${m.service}`);
		return from.length ? [{ name: s.name, from }] : [];
	}));
	const those = (cells: (typeof rows)[number]['cells'], cell: string) => cells.filter((c) => c.v?.cell === cell).map((c) => c.b.name);

	type Ask = { title: string; button: string; lead: string; danger?: boolean };
	/** Runs one change and reads the page again. Answers '' when done, undefined when the person said no, else the error. */
	async function run(q: Ask, call: (confirm?: string[]) => ActionCall): Promise<string | undefined> {
		if (busy) return undefined;
		busy = true;
		error = null;
		beside = '';
		status = 'Checking what this changes…';
		let parted = false;
		try {
			const out = await withStepUp(() =>
				change(call, async (lines) => {
					const yes = await confirm!.ask({ ...q, lines });
					parted = yes && grouped(lines).stop.length > 0;
					status = yes ? 'Saving…' : 'Nothing was changed.';
					return yes;
				})
			);
			if (!out) {
				status = 'Nothing was changed.';
				return undefined;
			}
			status = saved(out, parted);
			result = undefined;
			const said = status;
			await load();
			status = said;
			return '';
		} catch (e) {
			const msg = await loadErrorMessage(e);
			status = '';
			return msg;
		} finally {
			busy = false;
		}
	}
	/** A change made from the page itself: a refusal is shown at the top and takes the focus. */
	async function act(q: Ask, call: (confirm?: string[]) => ActionCall): Promise<boolean> {
		const msg = await run(q, call);
		if (msg) {
			error = msg;
			await tick();
			alerts?.focus();
		}
		return msg === '';
	}

	type Changes = { create?: { name: string; services: string[] }[]; join?: object[]; leave?: object[]; internet?: { service: string; on: boolean }[] };
	const save = (input: Changes) => (confirm?: string[]) => actionCall('networks.save', { project, ...input, confirm } as never);
	const applyNow = () => act({ title: `Apply the saved networks of ${project} again?`, button: 'Apply', lead: '' }, save({}));
	/** The warning line, and its button with it, goes once nothing is pending. */
	async function applyShown() {
		if ((await applyNow()) && !pending.length) yours?.focus();
	}
	async function tryAgain() {
		if (stale) await refresh();
		else await load();
		await tick();
		if (data && !stale) yours?.focus(); // "Try again" is gone
	}

	// ---- add a network, and change who is in one ---------------------------
	let dialog: Dialog | undefined = $state();
	let editing: Network | undefined = $state();
	let name = $state('');
	let picked: string[] = $state([]);
	let nameError = $state('');
	let formError = $state('');
	let nameField: HTMLInputElement | undefined = $state();
	function edit(n?: Network) {
		editing = n;
		name = n?.name ?? '';
		picked = (n?.members ?? []).map(named);
		nameError = formError = unheard = '';
		dialog?.open();
	}
	/** Who the dialog offers: this project's services, and for a shared network those of the server's other projects. A
	    connection pooler follows its database and is never chosen. */
	const choices = $derived([
		...services.filter((s) => s.kind !== 'pooler').map((s) => `${project}/${s.name}`),
		...(editing?.shared ? (data?.elsewhere ?? []).map(named) : [])
	]);
	/** A refusal of the name, said again for a screen reader when the field has the focus already (Enter in it). */
	let unheard = $state('');
	async function refused(msg: string) {
		const there = document.activeElement === nameField;
		nameError = msg;
		unheard = '';
		await tick();
		nameField?.focus();
		if (there) unheard = msg;
	}
	/** The dialog stays, with what was typed, until the change is made. */
	async function inDialog(q: Ask, input: Changes) {
		formError = unheard = '';
		const msg = await run(q, save(input));
		if (msg === '') {
			dialog?.close();
			// Said again now: what changed behind an open dialog is likely not announced.
			const said = status;
			status = '';
			await tick();
			status = said;
		} else if (msg) formError = `${msg.replace(/\.?$/, '.')} Change what you chose and save again, or cancel.`;
	}
	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		nameError = '';
		const n = editing;
		if (!n) {
			const made = name.trim();
			if (!/^[a-z][a-z0-9-]{0,29}$/.test(made)) return refused('Use lower case letters, digits and dashes, starting with a letter.');
			if (networks.some((x) => x.name === made)) return refused(`There is already a network called ${made}.`);
			const members = picked.map((p) => p.split('/')[1]);
			await inDialog(
				{ title: `Add the network ${made} to ${project}?`, button: 'Add network', lead: `A network ${made} is made${members.length ? ` with ${list(members)}. A service in a network of its own reaches only the services it shares a network with.` : ' with no service in it.'}` },
				{ create: [{ name: made, services: members }] }
			);
			return;
		}
		const before = (n.members ?? []).map(named);
		const as = (ref: string) => ({ network: n.id, project: ref.split('/')[0], service: ref.split('/')[1] });
		const join = picked.filter((p) => !before.includes(p)).map(as);
		const leave = before.filter((p) => !picked.includes(p)).map(as);
		if (!join.length && !leave.length) {
			dialog?.close();
			status = 'No changes.';
			return;
		}
		await inDialog({ title: `Change the network ${n.name} of ${project}?`, button: 'Save', lead: `Who is in ${n.name} changes.` }, { join, leave });
	}
	async function remove(n: Network) {
		const done = await act(
			{ title: `Remove network ${n.name} from ${project}?`, button: 'Remove network', lead: `The network ${n.name} is removed. The services stay as they are.`, danger: true },
			(confirm) => actionCall('networks.delete', { project, network: n.id, confirm } as never)
		);
		if (done) yours?.focus(); // its own button is gone with it
	}

	// ---- presets -------------------------------------------------------------
	const PRESETS = [
		{ id: 'open', name: 'Open project', words: 'Every service reaches every other. The default.' },
		{ id: 'database', name: 'Protect the database', words: 'Only the services that use the data can reach it.' }
	] as const;
	function preset(p: (typeof PRESETS)[number]['id']) {
		if (data?.preset === p) {
			if (pending.length) void applyNow();
			else status = 'Already in use.';
			return;
		}
		const q: Ask =
			p === 'open'
				? { title: `Open ${project} again?`, button: 'Open the project', danger: true, lead: `Every network of your own in ${project} is removed. Every service of ${project} then reaches every other.` }
				: { title: `Protect the database of ${project}?`, button: 'Protect the database', lead: `Your own networks in ${project} are replaced by two: database, for the database and the services that use it, and app, for every app.` };
		void act(q, (confirm) => actionCall('networks.preset', { project, preset: p, confirm } as never));
	}

	// ---- internet -------------------------------------------------------------
	/** The result of the last change made in the Internet card, also shown there: the status line is at the top. */
	let beside = $state('');
	const setInternet = async (s: Service) =>
		(await act(
			s.no_internet
				? { title: `Allow internet for ${s.name} of ${project}?`, button: 'Allow internet', lead: `${s.name} can open connections to the internet again.` }
				: { title: `Cut ${s.name} of ${project} off the internet?`, button: 'Cut off internet', lead: `${s.name} can no longer open connections to the internet. The server itself stays reachable.`, danger: true },
			save({ internet: [{ service: s.name, on: s.no_internet }] })
		)) && (beside = status);
	const domains = (s: Service) => (s.public ?? []).filter((p) => !p.startsWith('public port') && p !== 'database access from outside');
	const blocked = (s: Service) => !s.no_internet && (s.public ?? []).length > 0;

	async function copy(text: string) {
		try {
			await navigator.clipboard.writeText(text);
			status = `Copied ${text}.`;
		} catch {
			status = 'Could not copy: select the text and copy it yourself.';
		}
	}

	// ---- test a connection ----------------------------------------------------
	let from = $state('');
	let to = $state('');
	let testing = $state(false);
	let result: { ok: boolean | null; text: string } | undefined = $state();
	const everyone = $derived([...services.map((s) => `${project}/${s.name}`), ...shared.flatMap((n) => there(n).map(named))]);
	$effect(() => {
		if (!everyone.includes(from) && services.length) from = `${project}/${services[0].name}`;
		if (!everyone.includes(to) && everyone.length > 1) to = everyone.find((r) => r !== from)!;
	});
	const short = (ref: string) => (ref.startsWith(`${project}/`) ? ref.slice(project.length + 1) : ref);
	const pair = (ref: string): Member => ({ project: ref.split('/')[0], service: ref.split('/')[1] });
	/** What the settings lead one to expect, and what to do next. */
	function next(found: boolean): string {
		const ok = reaches(pair(from), pair(to), nets);
		if (!ok) return ` Expected: the settings keep them apart. To allow it, put both in one network.`;
		const waiting = services.some((s) => s.pending && [from, to].includes(`${project}/${s.name}`));
		const running = found ? `check that ${short(to)} listens on that port` : `check that ${short(to)} is running`;
		return ` The settings say they should reach: ${running}.${waiting ? ' A change is not applied yet: use Apply now.' : ''}`;
	}
	function told(r: TestResult): { ok: boolean | null; text: string } {
		const [a, b] = [short(from), short(to)];
		const at = `${r.name}:${r.port}`;
		switch (r.result) {
			case 'reached': {
				const text = `${a} reaches ${b} at ${at}${r.through ? ` through ${r.through}` : ''}. Answered in ${r.ms} ms.`;
				if (reaches(pair(from), pair(to), nets)) return { ok: true, text };
				const todo = !pending.length ? 'see the warnings' : controls ? 'use Apply now' : 'ask an administrator to apply it';
				return { ok: null, text: `${text} The settings keep them apart: ${todo}.` };
			}
			case 'refused':
				return { ok: false, text: `${a} finds ${b} at ${at}, but nothing answers on that port. Check that ${b} listens on ${r.port}.` };
			case 'not_found':
				return { ok: false, text: `${a} cannot find ${b} by the name ${r.name}.${next(false)}` };
			case 'timeout':
				return { ok: false, text: `${a} got no answer from ${b} at ${at}.${next(true)}` };
			default:
				return { ok: null, text: `Not tested: ${r.detail || 'it could not be tried'}.` };
		}
	}
	async function test(e: SubmitEvent) {
		e.preventDefault();
		if (testing) return;
		if (from === to) return void (result = { ok: null, text: 'Choose two different services.' });
		testing = true;
		result = undefined;
		try {
			result = told(await runAction<TestResult>('networks.test', { from: pair(from), to: pair(to) } as never));
		} catch (err) {
			const msg = await loadErrorMessage(err);
			if (msg !== undefined) result = { ok: null, text: `Not tested: ${msg}` };
		} finally {
			testing = false;
		}
	}
</script>

<Alerts {error} {status} bind:this={alerts} />

{#if !data}
	<p class="note">{error ? 'Status unknown: could not read the networks.' : 'Reading the networks…'}</p>
	{#if error}<p><button type="button" bind:this={retry} onclick={tryAgain}>Try again</button></p>{/if}
{:else}
	{#if stale}<p class="warnline"><StatusIcon name="warn" /> Could not refresh. Shown as read at {readAt}. <button type="button" bind:this={retry} onclick={tryAgain}>Try again</button></p>{/if}
	<div class="bar">
		<p>Which services of {project} can reach each other.</p>
		<div class="actions">
			{#if isAdmin()}<a class="button" href="/docker/networks{data.server ? `?server=${encodeURIComponent(data.server)}` : ''}">All networks on the server</a>{/if}
			<button type="button" onclick={refresh} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
			{#if controls}<button type="button" class="primary" onclick={() => edit()}>Add network</button>{/if}
		</div>
	</div>
	{#if !isAdmin()}<p class="note">Only an administrator can change networks.</p>{/if}
	{#if data.unsupported}<p class="warnline"><StatusIcon name="warn" /> {data.unsupported}. The controls are off.</p>{/if}
	{#if data.doubt}<p class="warnline"><StatusIcon name="warn" /> {data.doubt.replace(/\.?$/, '.')}</p>{/if}
	{#if pending.length}
		<p class="warnline">
			<StatusIcon name="warn" /> Not applied yet for {list(pending)}. They still reach what they reached before.
			{#if data.held}<span id="networks-held">By itself nothing is applied here: {data.held}.</span>{/if}
			{#if controls}<button type="button" onclick={applyShown} aria-describedby={data.held ? 'networks-held' : undefined}>Apply now</button>{#if !data.held}<span class="small">Or deploy the service again.</span>{/if}{:else}<span class="small">Ask an administrator to apply it.</span>{/if}
		</p>
	{/if}

	<h2 class="group" tabindex="-1" bind:this={yours}>Your networks</h2>
	<p class="explain">Services with a network of their own talk only inside the networks they share. Changes apply at once, without a restart.</p>
	{#if controls && !data.preview}
		<div class="presets" role="group" aria-label="Presets">
			{#each PRESETS as p (p.id)}
				<button type="button" aria-pressed={data.preset === p.id} onclick={() => preset(p.id)}>
					<b>{p.name}</b><span>{p.words}</span>
					{#if data.preset === p.id}<span class="inuse"><StatusIcon name={pending.length ? 'warn' : 'ok'} /> {pending.length ? 'Not applied yet' : 'In use'}</span>{/if}
				</button>
			{/each}
		</div>
	{/if}
	<div class="nets">
		{#each own as n (n.id)}
			<section class="box" aria-label="Network {n.name}">
				<div class="row1">
					<h3>{n.name}</h3>
					{#if controls}<MenuButton compact label="Actions for {n.name}" items={[{ label: 'Change services', onpick: () => edit(n) }, 'separator', { label: 'Remove', danger: true, onpick: () => void remove(n) }]} />{/if}
				</div>
				<ul class="chips" role="list">{#each here(n) as m (m)}<li>{m}</li>{:else}<li class="none">No services</li>{/each}</ul>
				{#if n.foreign?.length}<p class="small">Also on it, not made by ServerDock: {list(n.foreign)}. It reaches the services in this network.</p>{/if}
			</section>
		{:else}
			<p class="nothing">No network of your own. Every service of the project reaches every other by name.</p>
		{/each}
	</div>

	{#each shared as n (n.id)}
		<section class="box shared" aria-label="Shared network {n.name}">
			<div class="row1">
				<h3>{n.name}</h3>
				<Badge symbol="⇄" word="Shared" />
				{#if controls && !data.preview}<button type="button" onclick={() => edit(n)}>Change services<span class="sr"> in {n.name}</span></button>{/if}
			</div>
			{#if data.preview}<p class="small">A preview is never in a shared network.</p>{/if}
			{#if here(n).length && there(n).length}
				<p>{list(here(n))} here and {list(there(n).map(named))} can reach each other, on every port.</p>
				<ul class="long" role="list">
					{#each here(n) as m (m)}
						<li><code>{m}.{project}.internal</code> <button type="button" onclick={() => copy(`${m}.${project}.internal`)}>Copy<span class="sr"> the name of {m}</span></button></li>
					{/each}
				</ul>
				<p class="small">From another project, use this long name.</p>
			{:else if here(n).length}<p>{list(here(n))} of {project} is in it. No service of another project is.</p>
			{:else if there(n).length}<p>No service of {project} is in it. In it: {list(there(n).map(named))}.</p>
			{:else}<p>No service is in it.</p>{/if}
		</section>
	{/each}

	<h2 class="group">Made by ServerDock</h2>
	<div class="nets">
		<section class="box">
			<h3>Website access</h3>
			<p>Every app with a domain is reachable by the proxy. Nothing to set up.</p>
		</section>
		<section class="box">
			<h3>Project network</h3>
			<p>Services find each other by name, such as <code>http://api:8080</code></p>
			<p class="small">{own.length === 0 ? `Now: every service of ${project}.` : unplaced.length ? `Now: only services with no network of their own: ${list(unplaced)}.` : 'Now: no service, each has a network of its own.'}</p>
		</section>
	</div>

	{#if services.length}
		<Card id="internet" title="Internet">
			<ul class="internet" role="list">
				{#each services as s (s.name)}
					<li>
						<b>{s.name}</b>
						<span class="net">Internet: {s.kind === 'pooler' ? `Follows ${s.database}` : internet(s)}</span>
						{#each s.warnings ?? [] as w (w)}<span class="small">{w}</span>{/each}
						{#if controls && s.kind !== 'pooler'}
							{#if blocked(s)}
								<span class="small"
									>Cannot be cut off: reachable from outside at {list(s.public ?? [])}.
									{#if domains(s).length === (s.public ?? []).length}<a href="/services/{project}/{s.name}/domains">Remove that domain first<span class="sr"> of {s.name}</span></a>.
									{:else}<a href="/services/{project}/{s.name}/settings">Close that first<span class="sr"> for {s.name}</span></a>.{/if}</span
								>
							{:else}<button type="button" onclick={() => void setInternet(s)}>{s.no_internet ? 'Allow internet' : 'Cut off internet'}<span class="sr"> for {s.name}</span></button>{/if}
						{/if}
					</li>
				{/each}
			</ul>
			{#if beside}<p class="small" data-testid="internet-said">{beside}</p>{/if}
		</Card>

		<Card id="reach" title="Who can reach whom">
			<p class="note">From the settings, not measured. Read a row from the left: can this service reach the one in the column.</p>
			<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls must be reachable) -->
			<div class="scroll wide" role="group" aria-label="Who can reach whom" tabindex="0">
				<table>
					<caption class="sr">Who can reach whom in {project}</caption>
					<thead><tr><th scope="col">From, to</th>{#each services as s (s.name)}<th scope="col">{s.name}</th>{/each}</tr></thead>
					<tbody>
						{#each rows as r (r.a.name)}
							<tr>
								<th scope="row">{r.a.name}</th>
								{#each r.cells as c (c.b.name)}
									<td>
										{#if !c.v}<span class="faint">Itself</span>
										{:else if c.v.cell === 'yes'}<span class="yes"><StatusIcon name="ok" /> Yes</span>
										{:else if c.v.cell === 'no'}<span class="faint">No</span>
										{:else}<span class="yes"><StatusIcon name="warn" /> {CELL_WORD[c.v.cell]}</span>{/if}
									</td>
								{/each}
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
			<!-- On a phone a table of names has no room: one block for each service. -->
			<ul class="narrow" role="list" data-testid="reach-list">
				{#each rows as r (r.a.name)}
					<li>
						<b>{r.a.name}</b>
						<!-- "nothing" only when that is known: not while a change is pending or not certain. -->
						{#if those(r.cells, 'yes').length}<span>Reaches: {list(those(r.cells, 'yes'))}.</span>
						{:else if !those(r.cells, 'not_yet').length && !those(r.cells, 'not_certain').length}<span>Reaches: nothing.</span>{/if}
						{#if those(r.cells, 'no').length}<span>Does not reach: {list(those(r.cells, 'no'))}.</span>{/if}
						{#if those(r.cells, 'not_yet').length}<span>May still reach: {list(those(r.cells, 'not_yet'))}.</span>{/if}
						{#if those(r.cells, 'not_certain').length}<span>Not certain: {list(those(r.cells, 'not_certain'))}.</span>{/if}
					</li>
				{/each}
			</ul>
			{#if pending.length}<p class="small">Yes and No are the saved settings for {list(pending)} until applied.</p>{/if}
			{#each reasons as r (r)}<p class="small">{r}</p>{/each}
			{#each others as o (o.name)}<p class="small">From another project: {list(o.from)} can reach {o.name}.</p>{/each}
			{#each warnings as w (w)}<p class="small"><StatusIcon name="warn" /> {w}</p>{/each}
			{#each services.filter((s) => (s.public ?? []).length) as s (s.name)}<p class="small">{s.name} can also be reached from outside: {list(s.public ?? [])}.</p>{/each}
			<p class="small"><a class="alone" href={docUrl('guides/networks/#what-this-does-not-stop')}>What this does not stop</a></p>
		</Card>
	{/if}

	{#if everyone.length > 1}
		<Card id="test" title="Test a connection">
			<form class="test" onsubmit={test}>
				<div class="field"><label for="t-from">From</label><select id="t-from" bind:value={from} onchange={() => (result = undefined)}>{#each everyone as r (r)}<option value={r}>{short(r)}</option>{/each}</select></div>
				<div class="field"><label for="t-to">To</label><select id="t-to" bind:value={to} onchange={() => (result = undefined)}>{#each everyone as r (r)}<option value={r}>{short(r)}</option>{/each}</select></div>
				<button type="submit" aria-disabled={testing ? 'true' : undefined}>{testing ? 'Testing…' : 'Test'}</button>
			</form>
			<p class="small">It tries the name and one TCP connection from the first service. It does not say that others are kept out.</p>
			<div role="status">{#if testing}<p class="result">Testing…</p>{:else if result}<p class="result"><StatusIcon name={result.ok ? 'ok' : result.ok === false ? 'error' : 'warn'} /> <span>{result.text}</span></p>{/if}</div>
		</Card>
	{/if}
{/if}

<Dialog bind:this={dialog} title={editing ? `Change ${editing.name}` : 'Add network'}>
	<form onsubmit={submit} novalidate>
		{#if !editing}
			<Field id="n-name" label="Name" bind:value={name} bind:el={nameField} hint="Lower case letters, digits and dashes, starting with a letter." error={nameError} />
		{/if}
		<fieldset>
			<legend>Services</legend>
			{#each choices as r (r)}<label class="chk"><input type="checkbox" value={r} bind:group={picked} /> {short(r)}</label>{/each}
		</fieldset>
		<p class="note">A ticked service reaches only the services it shares a network with. This applies at once, without a restart.</p>
		<div role="alert">{#if formError}<p class="warnline"><StatusIcon name="error" /> {formError}</p>{:else if unheard}<span class="sr">{unheard}</span>{/if}</div>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save network'}</button></div>
	</form>
</Dialog>

<ConfirmReach bind:this={confirm} />

<style>
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		margin-bottom: 1.25rem;
	}
	.bar p,
	.bar .actions {
		margin: 0;
	}
	.bar p {
		color: var(--muted);
	}
	.bar .actions {
		gap: 0.5rem;
	}
	.group {
		margin: 0 0 0.625rem;
		font-size: 1.125rem;
	}
	.explain {
		margin: -0.25rem 0 0.875rem;
		color: var(--muted);
	}
	.warnline {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem;
		font-weight: 600;
	}
	.nets {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
		gap: 1.125rem;
		margin-bottom: 1.5rem;
	}
	.box {
		min-width: 0;
		padding: 0.875rem 1.125rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		overflow-wrap: anywhere;
	}
	.shared {
		margin-bottom: 1.125rem;
	}
	h3 {
		margin: 0;
		font-size: 0.9375rem;
	}
	.box p {
		margin: 0.5rem 0 0;
	}
	.row1 {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 0.75rem;
		min-height: var(--target);
	}
	.shared .row1 > :global(.badge) {
		margin-right: auto;
	}
	.presets {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin-bottom: 1.125rem;
	}
	.presets button {
		display: grid;
		align-content: start;
		gap: 0.125rem;
		flex: 1 1 16rem;
		padding: 0.625rem 0.875rem;
		text-align: left;
		background: var(--surface);
	}
	.presets button[aria-pressed='true'] {
		border: 2px solid var(--text);
	}
	.presets span {
		color: var(--muted);
		font-weight: 400;
	}
	.nothing {
		grid-column: 1 / -1;
		margin: 0;
		padding: 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		color: var(--muted);
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: 0.375rem;
		margin: 0.5rem 0 0;
		padding: 0;
		list-style: none;
	}
	.chips li {
		padding: 0.125rem 0.625rem;
		border: 1px solid var(--line-2);
		border-radius: 0.4375rem;
		background: var(--surface-soft);
		font-weight: 550;
	}
	.chips .none {
		border-style: dashed;
		color: var(--faint);
		font-weight: 400;
	}
	.internet {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.internet li {
		display: grid;
		grid-template-columns: minmax(6rem, 10rem) minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.125rem 1rem;
		min-height: var(--target);
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.internet li:last-child {
		border-bottom: 0;
	}
	.internet .small {
		grid-column: 2 / -1;
	}
	.internet button {
		grid-area: 1 / 3;
	}
	@media (max-width: 40rem) {
		.internet li {
			grid-template-columns: minmax(0, 1fr) auto;
		}
		.internet .net,
		.internet .small {
			grid-column: 1 / -1;
		}
		.internet button {
			grid-area: 1 / 2;
		}
	}
	.scroll {
		overflow-x: auto;
	}
	.narrow {
		display: none;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.narrow li {
		display: grid;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line-2);
		overflow-wrap: anywhere;
	}
	@media (max-width: 40rem) {
		.scroll.wide {
			display: none;
		}
		.narrow {
			display: block;
		}
	}
	.long {
		margin: 0.5rem 0 0;
		padding: 0;
		list-style: none;
	}
	.long li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.presets .inuse {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--text);
		font-weight: 600;
	}
	.group:focus {
		outline: none;
	}
	th,
	td {
		padding: 0.5rem 1rem 0.5rem 0;
		text-align: left;
		white-space: nowrap;
	}
	/* The names stay while a wide table is scrolled. */
	th:first-child {
		position: sticky;
		left: 0;
		background: var(--surface);
	}
	.alone {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.yes {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 600;
	}
	.faint {
		color: var(--faint);
	}
	.test {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: 0.75rem;
	}
	.test .field {
		flex: 0 1 16rem;
		margin: 0;
	}
	.result {
		display: flex;
		gap: 0.625rem;
		margin: 0.875rem 0 0;
	}
	fieldset {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(10rem, 1fr));
		margin: 0 0 0.75rem;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		overflow-wrap: anywhere;
	}
</style>
