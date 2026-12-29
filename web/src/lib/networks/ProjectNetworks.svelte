<script lang="ts">
	// The networks of one project (plan 0053): what the project page's Networks tab shows. Read on load, after a change
	// and by Refresh; no polling. Only an administrator changes anything; a member sees and tests.
	import { onDestroy, onMount, tick } from 'svelte';
	import { actionCall, runAction, withStepUp, type ActionCall } from '../api';
	import Alerts from '../Alerts.svelte';
	import Badge from '../Badge.svelte';
	import Card from '../Card.svelte';
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import Dialog from '../Dialog.svelte';
	import Field from '../Field.svelte';
	import MenuButton from '../MenuButton.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import { isAdmin } from '../me.svelte';
	import { loadErrorMessage } from '../services';
	import { change, internet, list, readNetworks, saved, type Network, type ProjectNetworks, type Service, type TestResult } from './networks';
	import { reaches, type Member } from './reach';

	let { project }: { project: string } = $props();

	let data: ProjectNetworks | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let loading = $state(true);
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		loading = true;
		try {
			const out = await readNetworks(project, c.signal);
			if (c === ctrl) [data, error] = [out, null];
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) [data, error] = [undefined, msg];
		} finally {
			if (c === ctrl) loading = false;
		}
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

	const ask = (title: string, button: string) => (lines: string[]) =>
		confirm!.ask({ title, lines: ['This changes who can reach whom:', ...lines, 'It applies now, without a restart. Open connections between services that part are closed.'], confirm: button });

	/** Runs one change and reads the page again. True: it was done. */
	async function run(title: string, button: string, call: (confirm?: string[]) => ActionCall): Promise<boolean> {
		if (busy) return false;
		busy = true;
		error = null;
		status = 'Saving…';
		try {
			const out = await withStepUp(() => change(call, ask(title, button)));
			if (!out) {
				status = 'Nothing was changed.';
				return false;
			}
			status = saved(out);
			await load();
			return true;
		} catch (e) {
			const msg = await loadErrorMessage(e);
			status = '';
			if (msg !== undefined) {
				error = msg;
				await tick();
				alerts?.focus();
			}
			return false;
		} finally {
			busy = false;
		}
	}

	const save = (title: string, input: { create?: { name: string; services: string[] }[]; join?: object[]; leave?: object[]; internet?: { service: string; on: boolean }[] }) =>
		run(title, 'Save', (confirm) => actionCall('networks.save', { project, ...input, confirm } as never));

	// ---- add a network, and change who is in one ---------------------------
	let dialog: Dialog | undefined = $state();
	let editing: Network | undefined = $state();
	let name = $state('');
	let picked: string[] = $state([]);
	let nameError = $state('');
	function edit(n?: Network) {
		editing = n;
		name = n?.name ?? '';
		picked = (n?.members ?? []).map(named);
		nameError = '';
		dialog?.open();
	}
	/** Who the dialog offers: this project's services, and for a shared network those of the server's other projects. */
	const choices = $derived([
		...services.map((s) => `${project}/${s.name}`),
		...(editing?.shared ? (data?.elsewhere ?? []).map(named) : [])
	]);
	async function submit(e: SubmitEvent) {
		e.preventDefault();
		const n = editing;
		if (!n) {
			const made = name.trim();
			if (!/^[a-z][a-z0-9-]{0,29}$/.test(made)) return void (nameError = 'Use lower case letters, digits and dashes, starting with a letter.');
			if (networks.some((x) => x.name === made)) return void (nameError = `There is already a network called ${made}.`);
			dialog?.close();
			await save(`Add the network ${made}?`, { create: [{ name: made, services: picked.map((p) => p.split('/')[1]) }] });
			return;
		}
		const before = (n.members ?? []).map(named);
		const as = (ref: string) => ({ network: n.id, project: ref.split('/')[0], service: ref.split('/')[1] });
		const join = picked.filter((p) => !before.includes(p)).map(as);
		const leave = before.filter((p) => !picked.includes(p)).map(as);
		dialog?.close();
		if (join.length || leave.length) await save(`Change ${n.name}?`, { join, leave });
	}
	const remove = (n: Network) =>
		run(`Remove ${n.name}?`, 'Remove network', (confirm) => actionCall('networks.delete', { project, network: n.id, confirm } as never));

	// ---- presets -------------------------------------------------------------
	const isOpen = $derived(own.length === 0);
	const isProtected = $derived(own.some((n) => n.name === 'database'));
	const preset = (p: 'open' | 'database') =>
		run(p === 'open' ? 'Open the project again?' : 'Protect the database?', p === 'open' ? 'Open the project' : 'Protect the database', (confirm) =>
			actionCall('networks.preset', { project, preset: p, confirm } as never)
		);

	// ---- internet -------------------------------------------------------------
	const setInternet = (s: Service) =>
		save(s.no_internet ? `Allow internet for ${s.name}?` : `Cut ${s.name} off the internet?`, { internet: [{ service: s.name, on: s.no_internet }] });
	const blocked = (s: Service) => (!s.no_internet && (s.public ?? []).length ? `It has ${list(s.public ?? [])}: remove that first.` : '');

	// ---- test a connection ----------------------------------------------------
	let from = $state('');
	let to = $state('');
	let testing = $state(false);
	let result: { ok: boolean | null; text: string } | undefined = $state();
	const everyone = $derived([...services.map((s) => `${project}/${s.name}`), ...shared.flatMap((n) => there(n).map(named))]);
	$effect(() => {
		if (!from && services.length) from = `${project}/${services[0].name}`;
		if (!to && services.length > 1) to = `${project}/${services[1].name}`;
	});
	const short = (ref: string) => (ref.startsWith(`${project}/`) ? ref.slice(project.length + 1) : ref);
	function told(r: TestResult): { ok: boolean | null; text: string } {
		const [a, b] = [short(from), short(to)];
		const at = `${r.name}:${r.port}`;
		switch (r.result) {
			case 'reached':
				return { ok: true, text: `${a} reaches ${b} at ${at} through ${r.through || 'the project network'}. Answered in ${r.ms} ms.` };
			case 'refused':
				return { ok: false, text: `${a} finds ${b} at ${at}, but nothing answers on that port.` };
			case 'not_found':
				return { ok: false, text: `${a} cannot find ${b} by the name ${r.name}.` };
			case 'timeout':
				return { ok: false, text: `${a} got no answer from ${b} at ${at}.` };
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
		const member = (ref: string) => ({ project: ref.split('/')[0], service: ref.split('/')[1] });
		try {
			result = told(await runAction<TestResult>('networks.test', { from: member(from), to: member(to) } as never));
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
	{#if error}<p><button type="button" onclick={() => load()}>Try again</button></p>{/if}
{:else}
	<div class="bar">
		{#if controls}<button type="button" class="primary" onclick={() => edit()}>Add network</button>{/if}
		<button type="button" onclick={() => !loading && load()} aria-disabled={loading ? 'true' : undefined}>Refresh</button>
		{#if isAdmin()}<a class="button" href="/docker/networks{data.server ? `?server=${encodeURIComponent(data.server)}` : ''}">All networks on the server</a>{/if}
	</div>
	{#if data.unsupported}<p class="warnline"><StatusIcon name="warn" /> {data.unsupported}. The controls are off.</p>{/if}
	{#if pending.length}
		<p class="warnline"><StatusIcon name="warn" /> Not applied yet for {list(pending)}.{#if controls}
				<button type="button" onclick={() => save('Apply again?', {})}>Apply now</button>{/if}</p>
	{/if}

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

	<h2 class="group">Your networks</h2>
	<p class="explain">Services with a network of their own talk only inside the networks they share. Changes apply at once, without a restart.</p>
	{#if controls && !data.preview}
		<div class="presets" role="group" aria-label="Presets">
			<button type="button" aria-pressed={isOpen} onclick={() => !isOpen && preset('open')}><b>Open project</b><span>Every service reaches every other. The default.</span></button>
			<button type="button" aria-pressed={isProtected} onclick={() => !isProtected && preset('database')}><b>Protect the database</b><span>Only the services that use the data can reach it.</span></button>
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
				{#if n.foreign?.length}<p class="small">Also on it, not made by ServerDock: {list(n.foreign)}.</p>{/if}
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
				{#if controls}<button type="button" onclick={() => edit(n)}>Change services<span class="sr"> in {n.name}</span></button>{/if}
			</div>
			{#if here(n).length && there(n).length}
				<p>{list(here(n))} here and {list(there(n).map(named))} can reach each other, on every port.</p>
				<p class="small">From another project, use the long name, such as <code>{here(n)[0]}.{project}.internal</code></p>
			{:else if here(n).length}<p>{list(here(n))} of {project} is in it. No service of another project is.</p>
			{:else if there(n).length}<p>No service of {project} is in it. In it: {list(there(n).map(named))}.</p>
			{:else}<p>No service is in it.</p>{/if}
		</section>
	{/each}

	{#if services.length}
		<Card id="internet" title="Internet">
			<ul class="internet" role="list">
				{#each services as s (s.name)}
					<li>
						<b>{s.name}</b>
						<span>Internet: {internet(s)}</span>
						{#each s.warnings ?? [] as w (w)}<span class="small">{w}</span>{/each}
						{#if controls}
							{#if blocked(s)}<span class="small">{blocked(s)}</span>
							{:else}<button type="button" onclick={() => setInternet(s)}>{s.no_internet ? 'Allow internet' : 'No internet'}<span class="sr"> for {s.name}</span></button>{/if}
						{/if}
					</li>
				{/each}
			</ul>
		</Card>

		<Card id="reach" title="Who can reach whom">
			<p class="note">From the settings, not measured. Read a row from the left: can this service reach the one in the column.{#if pending.length}{' '}Changes not applied yet are already shown.{/if}</p>
			<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls must be reachable) -->
			<div class="scroll" role="group" aria-label="Who can reach whom" tabindex="0">
				<table>
					<thead><tr><th scope="col">From \ to</th>{#each services as s (s.name)}<th scope="col">{s.name}</th>{/each}</tr></thead>
					<tbody>
						{#each services as a (a.name)}
							<tr>
								<th scope="row">{a.name}</th>
								{#each services as b (b.name)}
									<td>{#if a.name === b.name}<span class="faint">Itself</span>{:else if reach(a.name, b.name)}<span class="yes"><StatusIcon name="ok" /> Yes</span>{:else}<span class="faint">No</span>{/if}</td>
								{/each}
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
			{#each services.filter((s) => (s.public ?? []).length) as s (s.name)}<p class="small">{s.name} can also be reached from outside: {list(s.public ?? [])}.</p>{/each}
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
			<div role="status">{#if result}<p class="result"><StatusIcon name={result.ok ? 'ok' : result.ok === false ? 'error' : 'warn'} /> <span>{result.text}</span></p>{/if}</div>
		</Card>
	{/if}
{/if}

<Dialog bind:this={dialog} title={editing ? `Change ${editing.name}` : 'Add network'}>
	<form onsubmit={submit} novalidate>
		{#if !editing}<Field id="n-name" label="Name" bind:value={name} error={nameError} />{/if}
		<fieldset>
			<legend>Services</legend>
			{#each choices as r (r)}<label class="chk"><input type="checkbox" value={r} bind:group={picked} /> {short(r)}</label>{/each}
		</fieldset>
		<p class="note">This applies at once, without a restart.</p>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">Save network</button></div>
	</form>
</Dialog>

<ConfirmDialog bind:this={confirm} />

<style>
	.bar {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin-bottom: 1.25rem;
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
		cursor: default;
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
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1rem;
		min-height: var(--target);
		padding: 0.25rem 0;
		border-bottom: 1px solid var(--line-2);
	}
	.internet b {
		min-width: 8rem;
	}
	.internet button {
		margin-left: auto;
	}
	.scroll {
		overflow-x: auto;
	}
	th,
	td {
		padding: 0.5rem 1rem 0.5rem 0;
		text-align: left;
		white-space: nowrap;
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
