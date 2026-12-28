<script lang="ts">
	// PREVIEW (phase 3): a service's page. General is one page of sections with a filter and a list that follows the scroll.
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { entries } from '../../../../../lib/preview/project/actions';
	import { ui } from '../../../../../lib/preview/project/ui.svelte';
	import { openMenu } from '../../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import StateWord from '../../../../../lib/preview/project/StateWord.svelte';
	import { deploy, deployLine, find, say, shop, services } from '../../../../../lib/preview/project/state.svelte';

	const name = $derived(page.url.searchParams.get('name') ?? 'api');
	const s = $derived(find(name));
	const TABS = ['General', 'Deploys', 'Logs', 'Monitoring', 'Environment'];
	let tab = $state('General');

	const data = $derived(s?.kind === 'database' || s?.kind === 'cache');
	const volume = $derived(s?.name === 'db' ? { name: 'shop-db-data', path: '/var/lib/postgresql/data', size: '2.4 GB' } : s?.name === 'cache' ? { name: 'shop-cache-data', path: '/data', size: '38 MB' } : null);
	const inShared = $derived(!!s && shop.shared.members.includes(s.name));
	const inside = $derived(s && s.port ? (data ? `${s.name}:${s.port}` : `http://${s.name}:${s.port}`) : '');
	const reachers = $derived(s ? services().filter((o) => o.name !== s.name && (shop.networks.some((n) => n.members.includes(o.name) && n.members.includes(s.name)) || ![o.name, s.name].some((x) => shop.networks.some((n) => n.members.includes(x))))).map((o) => o.name) : []);

	// ---- the filter: a row shows when its words, or its section's name, have what was typed -----
	let q = $state('');
	const SECTIONS = [
		{ id: 'source', title: 'Source', rows: { a: 'repository image git source', b: 'branch tag version', c: 'build dockerfile', d: 'auto deploy push webhook' } },
		{ id: 'networking', title: 'Networking', rows: { domains: 'domain domains dns https certificate address website add', reach: 'who can reach this app internet services other projects address copy network connection port test' } },
		{ id: 'deploy', title: 'Deploy', rows: { a: 'strategy zero downtime', b: 'health check path', c: 'start command' } },
		{ id: 'resources', title: 'Resources', rows: { a: 'memory limit ram', b: 'cpu limit processor' } },
		{ id: 'volumes', title: 'Volumes', rows: { a: 'volume storage disk data folder mount' } },
		{ id: 'backups', title: 'Backups', rows: { a: 'backup restore schedule copy' } },
		{ id: 'schedules', title: 'Schedules', rows: { a: 'schedule job cron command' } },
		{ id: 'danger', title: 'Danger zone', rows: { a: 'stop', b: 'delete remove' } }
	] as const;
	const want = $derived(q.trim().toLowerCase());
	const row = (id: string, key: string) => {
		const sec = SECTIONS.find((x) => x.id === id)!;
		return !want || sec.title.toLowerCase().includes(want) || (sec.rows as Record<string, string>)[key].includes(want);
	};
	const shown = $derived(SECTIONS.filter((x) => Object.keys(x.rows).some((k) => row(x.id, k))));
	const has = (id: string) => shown.some((x) => x.id === id);

	// The list at the right marks the section at the top of the window.
	let current = $state('source');
	function follow() {
		const ids = shown.map((x) => x.id as string);
		let found = ids[0];
		for (const id of ids) if ((document.getElementById(`s-${id}`)?.getBoundingClientRect().top ?? Infinity) < 160) found = id;
		// At the very end the last short sections can never reach the top.
		if (scrollY > 0 && innerHeight + scrollY >= document.documentElement.scrollHeight - 4) found = ids.at(-1)!;
		current = found;
	}
	$effect(() => {
		void want;
		void tab;
		follow();
	});
	onMount(follow);
	function jump(e: MouseEvent, id: string) {
		e.preventDefault();
		const el = document.getElementById(`s-${id}`);
		el?.scrollIntoView({ block: 'start' });
		el?.querySelector<HTMLElement>('h2')?.focus({ preventScroll: true });
		current = id;
	}

	// ---- small changes -------------------------------------------------------
	let dialog: Dialog | undefined = $state();
	let title = $state('');
	let value = $state('');
	let hint = $state('');
	let apply: (v: string) => void = () => {};
	function change(t: string, v: string, h: string, done: (v: string) => void) {
		title = t;
		value = v;
		hint = h;
		apply = done;
		dialog?.open();
	}
	function save(e: SubmitEvent) {
		e.preventDefault();
		if (!value.trim()) return;
		apply(value.trim());
		dialog?.close();
	}
	let branch = $state('main');
	let health = $state('/health');
	let memory = $state('512 MB');
	let cpu = $state('1 CPU');
	let auto = $state(true);
	const saved = () => say(`Saved. ${name} gets it at the next deploy.`);
	function copy(t: string) {
		void navigator.clipboard?.writeText(t).catch(() => {});
		say(`Copied ${t}.`);
	}
	const addDomain = () => change('Add domain', '', 'For example www.shop.example.com. Its DNS must point to this server.', (v) => { s!.domains.push({ name: v, on: true, checked: '' }); say(`${v} added.`); });
	function checkDns(i: number) {
		const d = s!.domains[i];
		d.checked = 'checking';
		setTimeout(() => (d.checked = 'ok'), 700);
	}
</script>

<svelte:window onscroll={follow} />

<svelte:head><title>{name} · {shop.name} · ServerDock</title></svelte:head>

{#if !s}
	<PageHeading>Service not found</PageHeading>
	<p>There is no service called <code>{name}</code> in {shop.env}. <a href="/preview/project">Back to the project</a></p>
{:else}
	<div class="head">
		<div class="who">
			<span class="sq" aria-hidden="true"><PIcon name={s.name === 'mailer' ? 'image' : s.kind} /></span>
			<div>
				<PageHeading>{s.name}</PageHeading>
				<p class="sub state"><StateWord state={s.state} /><span>{s.type}</span><span>{s.deploy ? deployLine(s) : 'Never deployed'}</span></p>
			</div>
		</div>
		<div class="actions">
			<button type="button" class="primary" aria-disabled={s.state === 'deploying' ? 'true' : undefined} onclick={() => deploy(s.name)}><PIcon name="deploy" /> {s.state === 'deploying' ? 'Deploying…' : 'Deploy'}</button>
			<button type="button" onclick={() => ui.show({ kind: 'logs', name: s.name })}><PIcon name="logs" /> Logs</button>
			<button type="button" onclick={() => ui.show({ kind: 'terminal', name: s.name })}><PIcon name="terminal" /> Terminal</button>
			<button type="button" class="dots" aria-haspopup="menu" onclick={(e) => openMenu(`Actions for ${s.name}`, entries(s.name, false), e.currentTarget)}><PIcon name="more" /><span class="sr">More actions</span></button>
		</div>
	</div>

	<div class="tabs" role="group" aria-label="Service pages">
		{#each TABS as t (t)}<button type="button" aria-current={tab === t ? 'page' : undefined} onclick={() => (tab = t)}>{t}</button>{/each}
	</div>

	{#if tab !== 'General'}
		<div class="today">
			<p><b>{tab} stays as it is today.</b></p>
			<p>This preview only shows the new General page.</p>
		</div>
	{:else}
		<div class="layout">
			<div class="col">
				<input type="search" class="filter-all" aria-label="Filter settings" placeholder="Filter settings..." bind:value={q} />

				{#snippet line(label: string, val: string, act?: { label: string; run: () => void })}
					<div class="row">
						<span class="k">{label}</span>
						<span class="v">{val}</span>
						{#if act}<button type="button" onclick={act.run}>{act.label}<span class="sr"> {label}</span></button>{/if}
					</div>
				{/snippet}

				{#if has('source')}
					<section id="s-source">
						<h2 tabindex="-1">Source</h2>
						{#if row('source', 'a')}{@render line(s.kind === 'git' ? 'Repository' : 'Image', s.source || 'Not set yet', { label: 'Change', run: () => change(s.kind === 'git' ? 'Repository' : 'Image', s.source, '', (v) => { s.source = v; saved(); }) })}{/if}
						{#if row('source', 'b')}{#if s.kind === 'git'}{@render line('Branch', branch, { label: 'Change', run: () => change('Branch', branch, '', (v) => { branch = v; saved(); }) })}{:else}{@render line('Version', s.source.split(':')[1] ?? 'latest')}{/if}{/if}
						{#if row('source', 'c')}{@render line('Build', s.kind === 'git' ? 'Dockerfile at the root of the repository' : 'Nothing is built: the image is pulled')}{/if}
						{#if row('source', 'd') && s.kind === 'git'}
							<div class="row"><span class="k">Auto deploy</span><span class="v"><label class="chk"><input type="checkbox" role="switch" bind:checked={auto} onchange={() => say(auto ? 'Auto deploy is on.' : 'Auto deploy is off.')} /> Deploy on every push</label></span></div>
						{/if}
					</section>
				{/if}

				{#if has('networking')}
					<section id="s-networking">
						<h2 tabindex="-1">Networking</h2>
						{#if row('networking', 'domains')}
							<div class="part">
								<div class="parthead"><h3>Domains</h3>{#if !data}<button type="button" onclick={addDomain}><PIcon name="plus" /> Add domain</button>{/if}</div>
								{#each s.domains as d, i (d.name)}
									<div class="domain">
										<div class="dn">
											<code>{d.name}</code>
											<span class="small">{#if !d.on}Off: visitors do not reach the app here.{:else if d.checked === 'ok'}<StatusIcon name="ok" /> DNS points to this server.{:else if d.checked}Checking DNS…{:else}HTTPS, port {s.port}{/if}</span>
										</div>
										<div class="ctl">
											<button type="button" onclick={() => checkDns(i)}>Check DNS</button>
											<button type="button" class="icon" title="Edit" onclick={() => change('Edit domain', d.name, '', (v) => { d.name = v; d.checked = ''; say('Domain saved.'); })}><PIcon name="edit" /><span class="sr">Edit {d.name}</span></button>
											<button type="button" class="icon" title="Delete" onclick={() => change(`Delete ${d.name}? Type the domain to confirm`, '', 'Visitors stop reaching the app at this address.', (v) => { if (v !== d.name) return say('The name did not match. Nothing was deleted.'); s.domains.splice(i, 1); say(`${v} deleted.`); })}><PIcon name="trash" /><span class="sr">Delete {d.name}</span></button>
											<label class="chk"><input type="checkbox" role="switch" bind:checked={d.on} onchange={() => say(`${d.name} is ${d.on ? 'on' : 'off'}.`)} /> {d.on ? 'On' : 'Off'}<span class="sr">, {d.name}</span></label>
										</div>
									</div>
								{:else}
									<p class="empty">{data ? 'A database has no domain. Services reach it by name.' : 'No domain. The app is not on the internet.'}</p>
								{/each}
							</div>
						{/if}
						{#if row('networking', 'reach')}
							<div class="part">
								<div class="parthead"><h3>Who can reach this app</h3><a class="button" href="/preview/project/networks#test-title">Test connection</a></div>
								<dl class="reach">
									<div>
										<dt>Internet</dt>
										<dd>
											{#each s.domains.filter((d) => d.on) as d (d.name)}
												<span class="addr"><code>https://{d.name}</code><button type="button" onclick={() => copy(`https://${d.name}`)}><PIcon name="copy" /> Copy<span class="sr"> https://{d.name}</span></button></span>
											{:else}<span>No. It has no domain that is on.</span>{/each}
										</dd>
									</div>
									<div>
										<dt>Services in {shop.name}</dt>
										<dd>
											{#if inside && reachers.length}<span class="addr"><code>{inside}</code><button type="button" onclick={() => copy(inside)}><PIcon name="copy" /> Copy<span class="sr"> {inside}</span></button></span><span class="small">{reachers.join(', ')}</span>
											{:else}<span>{inside ? 'No other service shares a network with it.' : 'It listens on no port.'}</span>{/if}
										</dd>
									</div>
									<div>
										<dt>Other projects</dt>
										<dd>
											{#if inShared}<span class="addr"><code>{s.name}.{shop.name}:{s.port}</code><button type="button" onclick={() => copy(`${s.name}.${shop.name}:${s.port}`)}><PIcon name="copy" /> Copy<span class="sr"> {s.name}.{shop.name}</span></button></span><span class="small">blog, through {shop.shared.name}</span>
											{:else}<span>No.</span>{/if}
										</dd>
									</div>
								</dl>
							</div>
						{/if}
					</section>
				{/if}

				{#if has('deploy')}
					<section id="s-deploy">
						<h2 tabindex="-1">Deploy</h2>
						{#if row('deploy', 'a')}{@render line('Strategy', volume ? 'Stop, then start: a short outage' : 'Start the new one first: no outage')}{/if}
						{#if row('deploy', 'b')}{@render line('Health check', data ? 'The database answers' : health, data ? undefined : { label: 'Change', run: () => change('Health check path', health, 'The path must answer 200.', (v) => { health = v; saved(); }) })}{/if}
						{#if row('deploy', 'c')}{@render line('Start command', s.kind === 'worker' ? 'node worker.js' : 'From the image')}{/if}
					</section>
				{/if}

				{#if has('resources')}
					<section id="s-resources">
						<h2 tabindex="-1">Resources</h2>
						{#if row('resources', 'a')}{@render line('Memory limit', memory, { label: 'Change', run: () => change('Memory limit', memory, '', (v) => { memory = v; saved(); }) })}{/if}
						{#if row('resources', 'b')}{@render line('CPU limit', cpu, { label: 'Change', run: () => change('CPU limit', cpu, '', (v) => { cpu = v; saved(); }) })}{/if}
					</section>
				{/if}

				{#if has('volumes')}
					<section id="s-volumes">
						<h2 tabindex="-1">Volumes</h2>
						{#if volume}{@render line(volume.name, `${volume.path}, ${volume.size}`)}{:else}<p class="empty">No volume. Files written by the app are lost at the next deploy.</p>{/if}
					</section>
				{/if}

				{#if has('backups')}
					<section id="s-backups">
						<h2 tabindex="-1">Backups</h2>
						{#if volume}{@render line('Every night at 03:00', 'Last one today, kept 14 days', { label: 'Back up now', run: () => say('Backup queued.') })}{:else}<p class="empty">Nothing to back up: this app keeps no data.</p>{/if}
					</section>
				{/if}

				{#if has('schedules')}
					<section id="s-schedules">
						<h2 tabindex="-1">Schedules</h2>
						{#if s.name === 'api'}{@render line('Clean old carts', 'Every hour: node jobs/carts.js', { label: 'Run now', run: () => say('Job queued.') })}{:else}<p class="empty">No scheduled job.</p>{/if}
					</section>
				{/if}

				{#if has('danger')}
					<section id="s-danger" class="danger">
						<h2 tabindex="-1">Danger zone</h2>
						{#if row('danger', 'a')}<div class="row"><span class="k">Stop</span><span class="v">It stops answering until you start it again.</span><button type="button" aria-disabled={s.state === 'stopped' ? 'true' : undefined} onclick={() => s.state !== 'stopped' && ui.show({ kind: 'stop', name: s.name })}>{s.state === 'stopped' ? 'Stopped' : 'Stop'}</button></div>{/if}
						{#if row('danger', 'b')}<div class="row"><span class="k">Delete</span><span class="v">Removes the service and its settings for good.</span><button type="button" class="danger-confirm" onclick={() => ui.show({ kind: 'delete', name: s.name })}>Delete service</button></div>{/if}
					</section>
				{/if}

				{#if !shown.length}
					<div class="today"><p><b>No setting matches “{q}”.</b></p><button type="button" onclick={() => (q = '')}>Clear the filter</button></div>
				{/if}
			</div>

			<nav class="toc" aria-label="Sections">
				<ul role="list">
					{#each shown as x (x.id)}<li><a href="#s-{x.id}" aria-current={current === x.id ? 'true' : undefined} onclick={(e) => jump(e, x.id)}>{x.title}</a></li>{/each}
				</ul>
			</nav>
		</div>
	{/if}
{/if}

<Dialog bind:this={dialog} {title}>
	<form onsubmit={save}>
		<Field id="chg" label="Value" bind:value {hint} />
		<div class="actions end"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">Save</button></div>
	</form>
</Dialog>

<style>
	.who {
		display: flex;
		align-items: center;
		gap: 0.875rem;
	}
	.sq {
		display: grid;
		place-items: center;
		flex: none;
		width: 3rem;
		height: 3rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--muted);
	}
	.who :global(h1) {
		margin: 0;
	}
	.sq :global(.picon) {
		width: 1.375rem;
		height: 1.375rem;
	}
	.state {
		display: flex;
		flex-wrap: wrap;
		gap: 0 1rem;
	}
	.state :global(.sw) {
		color: var(--text);
	}
	.head .actions button {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
	}
	.head .actions .dots {
		width: var(--target);
		padding: 0;
		flex: 0 0 auto;
	}
	.tabs {
		display: flex;
		gap: 1.5rem;
		margin-bottom: 1.25rem;
		border-bottom: 1px solid var(--line);
		overflow-x: auto;
		scrollbar-width: none;
	}
	.tabs button {
		flex: none;
		min-width: 0;
		padding: 0 0.125rem;
		border: 0;
		border-bottom: 2px solid transparent;
		border-radius: 0;
		background: none;
		color: var(--muted);
		font-weight: 500;
	}
	.tabs button:hover,
	.tabs button[aria-current] {
		color: var(--text);
		background: none;
	}
	.tabs button[aria-current] {
		border-bottom-color: var(--text);
	}
	.tabs button:focus-visible {
		outline-offset: -3px;
	}
	.layout {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 11rem;
		gap: 2rem;
		align-items: start;
	}
	.col {
		min-width: 0;
	}
	.filter-all {
		width: 100%;
		min-height: var(--target);
		margin-bottom: 1.125rem;
		padding: 0.25rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	section {
		margin-bottom: 1.125rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		scroll-margin-top: 0.5rem;
	}
	section.danger {
		border-color: var(--red);
	}
	h2 {
		margin: 0;
		padding: 0.875rem 1.25rem;
		border-bottom: 1px solid var(--line);
		font-size: 0.9375rem;
	}
	h2:focus {
		outline: none;
	}
	h2:focus-visible {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: -3px;
	}
	.row {
		display: grid;
		grid-template-columns: 10rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.25rem 1rem;
		margin: 0;
		padding: 0.625rem 1.25rem;
		border-bottom: 1px solid var(--line);
	}
	section > .row:last-child,
	.part:last-child {
		border-bottom: 0;
	}
	.k {
		color: var(--faint);
		overflow-wrap: anywhere;
	}
	.v {
		overflow-wrap: anywhere;
	}
	.part {
		padding: 0.75rem 1.25rem;
		border-bottom: 1px solid var(--line);
	}
	.parthead {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
	}
	h3 {
		margin: 0;
		font-size: 0.875rem;
	}
	.parthead button,
	.ctl button,
	.addr button {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.375rem;
	}
	.domain {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		margin-top: 0.625rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
	}
	.dn {
		display: grid;
		min-width: 0;
	}
	.small {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.ctl {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}
	.icon {
		width: var(--target);
		padding: 0;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.ctl .chk {
		min-width: 4rem;
	}
	.chk input {
		width: 1rem;
		height: 1rem;
		margin: 0;
	}
	.empty {
		margin: 0;
		padding: 0.75rem 1.25rem;
		color: var(--muted);
	}
	.part .empty {
		padding: 0.5rem 0 0;
	}
	.reach {
		margin: 0.25rem 0 0;
	}
	.reach > div {
		display: grid;
		grid-template-columns: 10rem minmax(0, 1fr);
		gap: 0.25rem 1rem;
		align-items: baseline;
		padding: 0.375rem 0;
	}
	dt {
		color: var(--faint);
	}
	dd {
		display: grid;
		gap: 0.25rem;
		margin: 0;
		min-width: 0;
	}
	.addr {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.75rem;
		min-height: var(--target);
	}
	.toc {
		position: sticky;
		top: calc(var(--bar-height) + 1rem);
	}
	.toc ul {
		margin: 0;
		padding: 0;
		list-style: none;
		border-left: 1px solid var(--line-2);
	}
	.toc a {
		display: flex;
		align-items: center;
		min-height: var(--target);
		margin-left: -1px;
		padding-left: 0.875rem;
		border-left: 2px solid transparent;
		color: var(--muted);
		text-decoration: none;
	}
	.toc a[aria-current] {
		border-left-color: var(--text);
		color: var(--text);
		font-weight: 600;
	}
	.today {
		padding: 2rem 1rem;
		border: 1px dashed var(--faint);
		border-radius: 0.75rem;
		text-align: center;
	}
	.today p {
		margin: 0 0 0.375rem;
		color: var(--muted);
	}
	.end {
		justify-content: flex-end;
	}
	@media (max-width: 68.75rem) {
		.layout {
			grid-template-columns: minmax(0, 1fr);
		}
		.toc {
			display: none;
		}
	}
	@media (max-width: 40rem) {
		.head .actions {
			flex-wrap: nowrap;
		}
		.head .actions button {
			gap: 0.375rem;
			padding-inline: 0.5rem;
		}
		.row {
			grid-template-columns: minmax(0, 1fr) auto;
		}
		.row .k {
			grid-column: 1 / -1;
		}
		.reach > div {
			grid-template-columns: minmax(0, 1fr);
		}
	}
</style>
