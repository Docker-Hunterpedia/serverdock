<script lang="ts">
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { openMenu } from '../../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { find, say, services, shop, via, type Network } from '../../../../../lib/preview/project/state.svelte';

	const names = $derived(services().map((s) => s.name));
	const own = $derived(shop.networks.map((n) => ({ ...n, members: n.members.filter((m) => names.includes(m)) })));
	const sharedHere = $derived(shop.shared.members.filter((m) => names.includes(m)));
	const list = (a: string[]) => (a.length > 1 ? `${a.slice(0, -1).join(', ')} and ${a.at(-1)}` : (a[0] ?? ''));

	// ---- add and change -----------------------------------------------------
	let dialog: Dialog | undefined = $state();
	let editing = $state('');
	let name = $state('');
	let picked: string[] = $state([]);
	let noInternet = $state(false);
	let error = $state('');
	function edit(n?: Network) {
		editing = n?.name ?? '';
		name = n?.name ?? '';
		picked = [...(n?.members ?? [])];
		noInternet = n?.noInternet ?? false;
		error = '';
		dialog?.open();
	}
	const restarts = $derived.by(() => {
		const old = shop.networks.find((n) => n.name === editing);
		return (old ? old.noInternet !== noInternet : noInternet) ? picked : [];
	});
	function save(e: SubmitEvent) {
		e.preventDefault();
		const n = name.trim();
		if (!/^[a-z][a-z0-9-]{0,29}$/.test(n)) return void (error = 'Use lower case letters, digits and dashes, starting with a letter.');
		if (n !== editing && (shop.networks.some((x) => x.name === n) || n === shop.shared.name)) return void (error = `There is already a network called ${n}.`);
		const next = { name: n, members: [...picked], noInternet };
		const note = restarts.length ? `${list(restarts)} ${restarts.length === 1 ? 'restarts' : 'restart'} to apply it.` : 'It applies now, without a restart.';
		shop.networks = editing ? shop.networks.map((x) => (x.name === editing ? next : x)) : [...shop.networks, next];
		dialog?.close();
		say(`Network ${n} saved. ${note}`);
	}
	function netMenu(n: Network, button: HTMLElement) {
		const real = shop.networks.find((x) => x.name === n.name)!;
		openMenu(
			`Actions for ${n.name}`,
			[
				{ label: 'Change services', icon: 'edit', onpick: () => edit(real) },
				{ label: n.noInternet ? 'Allow internet...' : 'No internet...', icon: 'lock', onpick: () => { edit(real); noInternet = !real.noInternet; } },
				'separator',
				{ label: 'Remove', icon: 'trash', danger: true, onpick: () => { shop.networks = shop.networks.filter((x) => x.name !== n.name); say(`Network ${n.name} removed. It applies now, without a restart.`); } }
			],
			button
		);
	}

	// ---- presets -------------------------------------------------------------
	const data = $derived(services().filter((s) => s.kind === 'database' || s.kind === 'cache').map((s) => s.name));
	const users = $derived(services().filter((s) => s.uses.some((u) => data.includes(u))).map((s) => s.name));
	const protect = $derived([...users, ...data]);
	const isOpen = $derived(shop.networks.length === 0);
	const isProtected = $derived(shop.networks.some((n) => n.members.length === protect.length && protect.every((m) => n.members.includes(m))));
	let presetDialog: Dialog | undefined = $state();
	let preset: 'open' | 'protect' = $state('open');
	function choose(p: typeof preset) {
		preset = p;
		presetDialog?.open();
	}
	function applyPreset() {
		if (preset === 'open') shop.networks = [];
		else {
			const others = shop.networks.filter((n) => n.name !== 'database');
			shop.networks = [...others, { name: 'database', members: protect, noInternet: false }];
		}
		presetDialog?.close();
		say('Saved. It applies now, without a restart.');
	}

	// ---- test a connection ----------------------------------------------------
	let from = $state('web');
	let to = $state('db');
	let result: { ok: boolean | null; text: string } | null = $state(null);
	let testing = $state(false);
	function test(e: SubmitEvent) {
		e.preventDefault();
		testing = true;
		result = null;
		setTimeout(() => {
			testing = false;
			const [a, b] = [find(from), find(to)];
			if (!a || !b) return;
			const down = [a, b].find((s) => s.state !== 'running');
			if (from === to) result = { ok: null, text: 'Choose two different services.' };
			else if (down) result = { ok: null, text: `Not tested: ${down.name} is not running.` };
			else if (via(from, to)) result = { ok: true, text: `${from} reaches ${to} at ${to}:${b.port || 80} through ${via(from, to)}. Answered in 1 ms.` };
			else result = { ok: false, text: `${from} cannot reach ${to}: they share no network. To allow it, put both in one network.` };
		}, 700);
	}
	function copy(t: string) {
		void navigator.clipboard?.writeText(t).catch(() => {});
		say(`Copied ${t}.`);
	}
</script>

<svelte:head><title>Networks · {shop.name} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Networks</PageHeading>
		<p class="sub">Which services of {shop.name} can reach each other.</p>
	</div>
	<div class="actions">
		<button type="button" class="primary" onclick={() => edit()}><PIcon name="plus" /> Add network</button>
		<a class="button" href="/preview/project/docker-networks">All networks on the server</a>
	</div>
</div>

<h2 class="group">Made by ServerDock</h2>
<div class="duo made">
	<section class="box">
		<h3><PIcon name="globe" /> Website access</h3>
		<p>Every app with a domain is reachable by the proxy. Nothing to set up.</p>
		<p class="small">Now: {list(services().filter((s) => s.domains.some((d) => d.on)).map((s) => s.name)) || 'no service'}.</p>
	</section>
	<section class="box">
		<h3><PIcon name="network" /> Project network</h3>
		<p>Services find each other by name, such as <code>http://api:8080</code></p>
		<p class="small">
			{#if !own.some((n) => n.members.length)}Now: every service of {shop.name}.
			{:else}Now: only services with no network of their own{#if names.some((n) => !own.some((x) => x.members.includes(n)))}: {list(names.filter((n) => !own.some((x) => x.members.includes(n))))}{/if}.{/if}
		</p>
	</section>
</div>

<h2 class="group">Your networks</h2>
<p class="explain">Services with a network of their own talk only inside the networks they share. Joining and leaving apply at once; turning internet off or on restarts the services.</p>

<div class="presets" role="group" aria-label="Presets">
	<button type="button" aria-pressed={isOpen} onclick={() => !isOpen && choose('open')}><b>Open project</b><span>Everyone reaches everyone. The default.</span>{#if isOpen}<em><PIcon name="check" /> In use</em>{/if}</button>
	<button type="button" aria-pressed={isProtected} onclick={() => !isProtected && choose('protect')}><b>Protect the database</b><span>Only the services that use the data can reach it.</span>{#if isProtected}<em><PIcon name="check" /> In use</em>{/if}</button>
</div>

<div class="nets">
	{#each own as n (n.name)}
		<section class="box" aria-label="Network {n.name}">
			<div class="row1">
				<h3><PIcon name="network" /> {n.name}</h3>
				{#if n.noInternet}<Badge symbol="⊘" word="No internet" tone="strong" />{/if}
				<button type="button" class="dots" aria-haspopup="menu" onclick={(e) => netMenu(n, e.currentTarget)}><PIcon name="more" /><span class="sr">Actions for {n.name}</span></button>
			</div>
			<ul class="chips" role="list">{#each n.members as m (m)}<li>{m}</li>{:else}<li class="none">No services</li>{/each}</ul>
		</section>
	{:else}
		<p class="nothing">No network of your own. Every service of the project reaches every other by name.</p>
	{/each}
</div>

<section class="box shared" aria-label="Shared network {shop.shared.name}">
	<div class="row1">
		<h3><PIcon name="network" /> {shop.shared.name}</h3>
		<Badge symbol="⇄" word="Shared with project blog" />
	</div>
	<div class="sides">
		<div><p class="small">{shop.name}</p><ul class="chips" role="list">{#each sharedHere as m (m)}<li>{m}</li>{:else}<li class="none">No services</li>{/each}</ul></div>
		<div><p class="small">blog</p><ul class="chips" role="list">{#each shop.shared.other as m (m)}<li>{m}</li>{/each}</ul></div>
	</div>
	{#if sharedHere.length}
		<p>{list(shop.shared.other)} in blog can reach {list(sharedHere)} here. No other service of {shop.name} is visible to blog.</p>
		<p class="addr"><span>Address for blog</span> <code>{sharedHere[0]}.{shop.name}</code> <button type="button" onclick={() => copy(`${sharedHere[0]}.${shop.name}`)}><PIcon name="copy" /> Copy</button></p>
	{:else}<p>No service of {shop.name} is in this network, so blog reaches nothing here.</p>{/if}
</section>

<div class="stack">
	<Card id="reach" title="Who can reach whom">
		<p class="note">Read a row from the left: can this service reach the one in the column.</p>
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls must be reachable) -->
		<div class="scroll" role="group" aria-label="Who can reach whom" tabindex="0">
			<table>
				<thead><tr><th scope="col">From \ to</th>{#each names as n (n)}<th scope="col">{n}</th>{/each}</tr></thead>
				<tbody>
					{#each names as a (a)}
						<tr>
							<th scope="row">{a}</th>
							{#each names as b (b)}
								<td>
									{#if a === b}<span class="self">Itself</span>
									{:else if via(a, b)}<span class="yes"><StatusIcon name="ok" /> Yes</span>
									{:else}<span class="no">No</span>{/if}
								</td>
							{/each}
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	</Card>
</div>

<Card id="test" title="Test a connection">
	<form class="test" onsubmit={test}>
		<div class="field"><label for="t-from">From</label><select id="t-from" bind:value={from} onchange={() => (result = null)}>{#each names as n (n)}<option>{n}</option>{/each}</select></div>
		<div class="field"><label for="t-to">To</label><select id="t-to" bind:value={to} onchange={() => (result = null)}>{#each names as n (n)}<option>{n}</option>{/each}</select></div>
		<button type="submit" aria-disabled={testing ? 'true' : undefined}>{testing ? 'Testing…' : 'Test'}</button>
	</form>
	<div role="status">{#if result}<p class="result"><StatusIcon name={result.ok ? 'ok' : result.ok === false ? 'error' : 'warn'} /> <span>{result.text}</span></p>{/if}</div>
</Card>

<Dialog bind:this={dialog} title={editing ? `Change ${editing}` : 'Add network'}>
	<form onsubmit={save} novalidate>
		<Field id="n-name" label="Name" bind:value={name} {error} readonly={!!editing} />
		<fieldset>
			<legend>Services</legend>
			{#each names as n (n)}<label class="chk"><input type="checkbox" value={n} bind:group={picked} /> {n}</label>{/each}
		</fieldset>
		<label class="chk"><input type="checkbox" bind:checked={noInternet} /> No internet: these services cannot call out through this network</label>
		{#if noInternet}<p class="hint">A service that is also in another network can still use that one.</p>{/if}
		<p class="note">{restarts.length ? `${list(restarts)} ${restarts.length === 1 ? 'restarts' : 'restart'} to apply this, for a few seconds.` : 'This applies at once, without a restart.'}</p>
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">{restarts.length ? 'Save and restart' : 'Save network'}</button></div>
	</form>
</Dialog>

<Dialog bind:this={presetDialog} title={preset === 'open' ? 'Open the project again?' : 'Protect the database?'} headingFirst>
	{#if preset === 'open'}
		<p>Your networks in {shop.name} are removed and every service reaches every other by name.</p>
	{:else}
		<p>A network called database is made for {list(protect)}.</p>
		<p>From then on, services talk only inside the networks they share. A service in no network stays in the project network.</p>
	{/if}
	<p class="note">This applies at once, without a restart.</p>
	<div class="actions"><button type="button" onclick={() => presetDialog?.close()}>Cancel</button><button type="button" class="primary" onclick={applyPreset}>{preset === 'open' ? 'Open the project' : 'Protect the database'}</button></div>
</Dialog>

<style>
	.head .primary {
		gap: 0.375rem;
	}
	.group {
		margin: 0 0 0.625rem;
	}
	.explain {
		margin: -0.25rem 0 0.875rem;
		color: var(--muted);
	}
	.made {
		margin-bottom: 1.75rem;
	}
	.box {
		min-width: 0;
		padding: 0.875rem 1.125rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.made .box {
		align-self: stretch;
		background: var(--surface-soft);
	}
	h3 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0;
		font-size: 0.9375rem;
	}
	.box p {
		margin: 0.5rem 0 0;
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
		flex: 1 1 18rem;
		padding: 0.625rem 0.875rem;
		text-align: left;
		background: var(--surface);
	}
	.presets button[aria-pressed='true'] {
		border-color: var(--text);
		cursor: default;
	}
	.presets span {
		color: var(--muted);
		font-weight: 400;
	}
	.presets em {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		font-style: normal;
		font-size: 0.8125rem;
	}
	.nets {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 22rem), 1fr));
		gap: 1.125rem;
		margin-bottom: 1.125rem;
	}
	.nothing {
		grid-column: 1 / -1;
		margin: 0;
		padding: 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		color: var(--muted);
	}
	.row1 {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.75rem;
		min-height: var(--target);
	}
	.dots {
		display: grid;
		place-items: center;
		width: var(--target);
		margin-left: auto;
		padding: 0;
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
	.shared {
		margin-bottom: 1.75rem;
	}
	.sides {
		display: flex;
		flex-wrap: wrap;
		gap: 0 3rem;
	}
	.sides .chips {
		margin-top: 0.25rem;
	}
	.addr {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.75rem;
	}
	.addr span {
		color: var(--muted);
	}
	.addr button {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
	}
	.scroll {
		overflow-x: auto;
	}
	table {
		width: 100%;
		table-layout: fixed;
		min-width: 34rem;
	}
	th,
	td {
		padding: 0.5rem 0.5rem 0.5rem 0;
		white-space: nowrap;
	}
	.yes {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 600;
	}
	.no,
	.self {
		color: var(--faint);
	}
	.test {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: 0.75rem;
	}
	.test .field {
		flex: 0 1 14rem;
		margin: 0;
	}
	.result {
		display: flex;
		gap: 0.625rem;
		margin: 0.875rem 0 0;
	}
	.result :global(.status-icon) {
		margin-top: 0.1875rem;
	}
	fieldset {
		margin: 0 0 0.75rem;
		padding: 0;
		border: 0;
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(9rem, 1fr));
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
	}
	.chk input {
		flex: none;
	}
	.actions {
		justify-content: flex-end;
	}
	.head .actions {
		justify-content: flex-start;
	}
</style>
