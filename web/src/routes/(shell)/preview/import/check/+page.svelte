<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import StateWord from '../../../../../lib/preview/project/StateWord.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { PROJECTS, SERVICES, VERDICT_WORD, gb, plural, type Service, type Verdict } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../../lib/preview/import/Note.svelte';
	import VerdictMark from '../../../../../lib/preview/import/Verdict.svelte';
	import { move, product, save, version } from '../../../../../lib/preview/import/move.svelte';

	const coolify = $derived(move.from === 'coolify');
	// Another server is read over its API, which already knows everything.
	const known = $derived(move.records || move.where === 'other');

	/** The example, as the chosen product names it. */
	const words = (text: string) => (coolify ? text.replaceAll('dokploy-network', 'coolify network').replaceAll('Traefik middleware “strip-prefix”', 'Proxy rule “strip-prefix”') : text);
	const locked = (s: Service) => coolify && s.id === 'shop/api';
	const reason = (s: Service) =>
		locked(s) ? 'Connect Git, and type PAYMENT_KEY: it is locked in Coolify, so it cannot be read back.' : s.reason;

	const domainsSeen = (s: Service) => (s.hiddenDomains && !known ? [] : s.domains);

	const total = $derived({
		projects: PROJECTS.length,
		services: SERVICES.length,
		running: SERVICES.filter((s) => s.running).length,
		databases: SERVICES.filter((s) => s.kind === 'database').length,
		domains: SERVICES.flatMap(domainsSeen).length,
		hidden: SERVICES.flatMap((s) => s.domains).length - SERVICES.flatMap(domainsSeen).length,
		gb: SERVICES.flatMap((s) => s.volumes).reduce((n, v) => n + v.gb, 0)
	});

	let filter = $state<Verdict | ''>('');
	let search = $state('');
	const matches = (s: Service) =>
		(!filter || s.verdict === filter) && `${s.project} ${s.name} ${s.image} ${s.domains.join(' ')}`.toLowerCase().includes(search.trim().toLowerCase());
	const groups = $derived(PROJECTS.map((p) => ({ name: p, all: SERVICES.filter((s) => s.project === p), shown: SERVICES.filter((s) => s.project === p && matches(s)) })).filter((g) => g.shown.length));
	let open = $state<Record<string, boolean>>({ shop: true });
	const filtering = $derived(!!filter || !!search.trim());
	const count = (list: Service[], v: Verdict) => list.filter((s) => s.verdict === v).length;
	const size = (list: Service[]) => list.flatMap((s) => s.volumes).reduce((n, v) => n + v.gb, 0);

	const ROOM = $derived(
		move.smallServer
			? { ram: 4, used: 3, need: 2.2, disk: 80, diskUsed: 60, diskNeed: 40 }
			: { ram: 8, used: 3.2, need: 2.2, disk: 160, diskUsed: 74, diskNeed: 40 }
	);
	const ramFree = $derived(+(ROOM.ram - ROOM.used).toFixed(1));
	const diskFree = $derived(ROOM.disk - ROOM.diskUsed);

	let checking = $state(false);
	let checked = $state('just now');
	function again() {
		if (checking) return;
		checking = true;
		setTimeout(() => {
			checking = false;
			checked = 'again just now';
		}, 900);
	}

	let risk: RiskDialog | undefined = $state();
	async function read() {
		const ok = await risk?.ask({
			title: `Read ${product()}’s records on this server?`,
			happens: `ServerDock reads ${product()}’s own database and settings files to find Git sources, schedules, backups and the other domains. It only reads.`,
			keeps: `These records contain secrets, such as passwords and keys. Only the owner can do this, and it is written in the activity log. Nothing in ${product()} is changed.`,
			confirm: `Read ${product()}’s records`
		});
		if (!ok) return;
		move.records = true;
		save();
	}
</script>

<svelte:head><title>We looked at this server · ServerDock</title></svelte:head>

<RiskDialog bind:this={risk} />

<Head step={1} title={move.where === 'here' ? 'We looked at this server' : 'We looked at your other server'} sub="{product()}{move.unknownVersion ? ', version not known,' : ` ${version()}`} and what it runs. Read only: nothing was changed.">
	{#snippet actions()}
		<a class="primary" href="/preview/import/choose">Choose what to move</a>
		<button type="button" onclick={again}>{checking ? 'Checking…' : 'Check again'}</button>
		<a class="button" href="/preview">Not now</a>
	{/snippet}
	{#snippet links()}
		<a href="/preview/import/check?server={move.smallServer ? '' : 'small'}">{move.smallServer ? 'Show a larger server' : 'Show a small server'}</a>
	{/snippet}
</Head>

<p class="sr" role="status">{checking ? 'Checking the server.' : `Checked ${checked}.`}</p>

<dl class="strip">
	<div><dt>Projects</dt><dd>{total.projects}</dd><dd class="small">Read {checked}</dd></div>
	<div><dt>Services</dt><dd>{total.services}</dd><dd class="small">{total.running} running, {total.services - total.running} stopped</dd></div>
	<div><dt>Databases</dt><dd>{total.databases}</dd><dd class="small">Counted as services too</dd></div>
	<div class:unknown={total.hidden}><dt>Domains</dt><dd>{total.domains}</dd><dd class="small">{total.hidden ? 'More are not known yet' : 'All read'}</dd></div>
	<div><dt>Data</dt><dd>{gb(total.gb)}</dd><dd class="small">In volumes</dd></div>
</dl>

{#if move.where === 'here'}
	{#if move.unknownVersion}
		<Note tone="warn" title="This {product()} version is not one ServerDock knows">
			<p>It will not read its records, because it could read them wrongly. What Docker shows is below. For the rest, use an API key.</p>
			<div class="actions"><a class="button" href="/preview/import?where=other">Use an API key</a></div>
		</Note>
	{:else if !move.records}
		<Note title="Some things are not known yet">
			<p>Docker alone does not show Git sources, schedules, backups or every domain.</p>
			<div class="actions">
				<button type="button" onclick={read}>Read {product()}’s records</button>
				<a class="button" href="/preview/import?where=other">Use an API key instead</a>
			</div>
		</Note>
	{:else}
		<Note tone="ok" title="{product()}’s records were read">Git sources, schedules, backups and all domains are filled in. This is in the activity log.</Note>
	{/if}

	<Card id="room" title="Room for both">
		<div class="room">
			{#each [{ label: 'Memory', free: ramFree, need: ROOM.need, used: ROOM.used, size: ROOM.ram }, { label: 'Disk', free: diskFree, need: ROOM.diskNeed, used: ROOM.diskUsed, size: ROOM.disk }] as r (r.label)}
				<div>
					<p class="rl"><StatusIcon name={r.free >= r.need ? 'ok' : 'warn'} /> <b>{r.label}: {r.free >= r.need ? 'enough' : 'not enough'}</b></p>
					<progress max={r.size} value={r.used} aria-label="{r.label} used now"></progress>
					<p class="small">{gb(r.used)} of {gb(r.size)} used now, {gb(r.free)} free. About {gb(r.need)} more is needed while both run.</p>
				</div>
			{/each}
		</div>
		{#if ramFree < ROOM.need}
			<p class="advice">ServerDock will copy and switch one app at a time, and you should stop apps you do not need first. A larger server or a new one is safer.</p>
		{/if}
	</Card>
{:else}
	<Note tone="ok" title="The old server is only read">Your apps arrive on this server. The other server keeps serving until you change DNS.</Note>
{/if}

<div class="list-tools">
	<div class="findbox">
		<label for="find" class="sr">Search projects and services</label>
		<input id="find" type="search" placeholder="Search projects and services" bind:value={search} />
	</div>
	<div class="chips" role="group" aria-label="Show">
		<button type="button" aria-pressed={filter === ''} onclick={() => (filter = '')}>All {SERVICES.length}</button>
		{#each ['auto', 'need', 'outside'] as const as v (v)}
			<button type="button" aria-pressed={filter === v} onclick={() => (filter = filter === v ? '' : v)}>{VERDICT_WORD[v]} {count(SERVICES, v)}</button>
		{/each}
	</div>
</div>

{#each groups as g (g.name)}
	<section class="project" aria-label="Project {g.name}">
		<h2>
			<button type="button" class="ph" aria-expanded={filtering || !!open[g.name]} onclick={() => (open[g.name] = !open[g.name])}>
				<span class="chev" aria-hidden="true"><PIcon name="chevron" /></span>
				<span class="pn">{g.name}</span>
				<span class="meta">{plural(g.all.length, 'service')}{size(g.all) ? `, ${gb(+size(g.all).toFixed(1))}` : ''}</span>
				<span class="marks">
					{#each ['outside', 'need', 'auto'] as const as v (v)}
						{#if count(g.all, v)}<VerdictMark verdict={v} count={count(g.all, v)} />{/if}
					{/each}
				</span>
			</button>
		</h2>
		{#if filtering || open[g.name]}
			<ul role="list">
				{#each g.shown as s (s.id)}
					<li>
						<div class="sh">
							<span class="ic"><PIcon name={s.kind} /></span>
							<h3>{s.name}</h3>
							<StateWord state={s.running ? 'running' : 'stopped'} />
							<span class="vm"><VerdictMark verdict={s.verdict} /></span>
						</div>
						<p class="why">{reason(s)}</p>
						<dl>
							{#if s.kind === 'git' || s.kind === 'worker' && s.git}
								<div><dt>Git source</dt><dd>{#if known}{s.git}{:else}<span class="nk">Not known yet</span>{/if}</dd></div>
							{/if}
							<div><dt>Image</dt><dd>{s.image}</dd></div>
							<div><dt>Domains</dt><dd>{#if s.hiddenDomains && !known}<span class="nk">Not known yet</span>{:else}{s.domains.join(', ') || 'None'}{/if}</dd></div>
							<div><dt>Volumes</dt><dd>{s.volumes.map((v) => `${v.name}, ${gb(v.gb)}`).join('; ') || 'None'}</dd></div>
							<div><dt>Ports</dt><dd>{s.ports}</dd></div>
							<div><dt>Scheduled jobs</dt><dd>{#if known}{s.job}{:else}<span class="nk">Not known yet</span>{/if}</dd></div>
							{#if s.kind === 'database'}<div><dt>Backups</dt><dd>{#if known}{s.backup}{:else}<span class="nk">Not known yet</span>{/if}</dd></div>{/if}
							<div><dt>Networks</dt><dd>{words(s.networks)}</dd></div>
						</dl>
						{#if s.extra}
							<ul class="extra" role="list">
								{#each s.extra as e (e.text)}
									<li><StatusIcon name={e.word === 'Does not move' ? 'error' : e.word === 'Protection' ? 'ok' : 'info'} /> <span><b>{e.word}:</b> {words(e.text)}</span></li>
								{/each}
							</ul>
						{/if}
						{#if locked(s)}
							<div class="locked">
								<p><PIcon name="lock" /> <b>Locked variable</b></p>
								<Field id="locked-key" label="PAYMENT_KEY" type="password" noManager bind:value={move.payment} hint="Saved with this move only. Coolify is not changed. You can also type it in the next step." />
							</div>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	</section>
{:else}
	<p class="unknown-note">No service matches. <button type="button" class="link" onclick={() => { filter = ''; search = ''; }}>Show all</button></p>
{/each}

<p class="foot">Not moved for any app: people and their sign-ins, running pull request previews, and webhooks. You set those up again.</p>

<style>
	.strip {
		display: grid;
		grid-template-columns: repeat(5, minmax(0, 1fr));
		margin: 0 0 1.125rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		overflow: hidden;
		gap: 1px;
		background: var(--line);
	}
	.strip > div {
		padding: 0.875rem 1rem;
		background: var(--bg);
	}
	.strip > div.unknown {
		outline: 1px dashed var(--faint);
		outline-offset: -4px;
	}
	dt {
		color: var(--faint);
		font-size: 0.6875rem;
		font-weight: 600;
		letter-spacing: 0.09em;
		text-transform: uppercase;
	}
	dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.strip dd {
		font-size: 1.375rem;
		font-weight: 600;
		letter-spacing: -0.03em;
	}
	.strip dd.small {
		font-size: 0.8125rem;
		font-weight: 400;
		letter-spacing: 0;
	}
	@media (max-width: 56.24rem) {
		.strip {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.strip > div:last-child {
			grid-column: 1 / -1;
		}
	}
	.room {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
		gap: 1rem 2rem;
	}
	.rl {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 0.375rem;
	}
	.room .small {
		margin: 0.375rem 0 0;
	}
	progress {
		display: block;
		width: 100%;
		height: 0.375rem;
		appearance: none;
		border: 0;
		border-radius: 999px;
		overflow: hidden;
		background: var(--surface-2);
	}
	progress::-webkit-progress-bar {
		background: var(--surface-2);
	}
	progress::-webkit-progress-value {
		background: var(--accent-mark);
	}
	progress::-moz-progress-bar {
		background: var(--accent-mark);
	}
	.advice {
		margin: 0.875rem 0 0;
		font-weight: 600;
	}
	.list-tools {
		margin: 1.5rem 0 0.875rem;
	}
	.findbox input {
		width: 100%;
		min-height: var(--target);
		padding: 0.25rem 0.75rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 0.625rem;
	}
	.chips button {
		border-radius: 999px;
		color: var(--muted);
	}
	.chips button[aria-pressed='true'] {
		color: var(--text);
		border-color: var(--text);
		background: var(--surface-2);
	}
	.project {
		margin: 0 0 0.75rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	h2 {
		margin: 0;
		font-size: 0.9375rem;
	}
	.ph {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.875rem;
		width: 100%;
		min-height: 3.25rem;
		padding: 0.5rem 1.25rem;
		border: 0;
		border-radius: 0.75rem;
		background: transparent;
		text-align: left;
	}
	.chev {
		display: grid;
		transform: rotate(-90deg);
	}
	.ph[aria-expanded='true'] .chev {
		transform: none;
	}
	.pn {
		font-weight: 600;
	}
	.meta {
		color: var(--faint);
		font-weight: 400;
		font-size: 0.8125rem;
	}
	.marks {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem 1rem;
		margin-left: auto;
		font-size: 0.8125rem;
	}
	.project > ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.project > ul > li {
		padding: 1rem 1.25rem;
		border-top: 1px solid var(--line);
	}
	.sh {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.875rem;
	}
	.ic {
		display: grid;
		place-items: center;
		width: 2rem;
		height: 2rem;
		border-radius: 0.5rem;
		background: var(--surface-soft);
		border: 1px solid var(--line);
	}
	h3 {
		margin: 0;
		font-size: 0.9375rem;
		overflow-wrap: anywhere;
	}
	.vm {
		margin-left: auto;
	}
	.why {
		margin: 0.5rem 0 0.75rem;
	}
	.project dl {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 17rem), 1fr));
		gap: 0.625rem 1.5rem;
		margin: 0;
		font-size: 0.8125rem;
	}
	.project dd {
		color: var(--muted);
	}
	.nk {
		display: inline-block;
		margin-top: 0.125rem;
		padding: 0 0.5rem;
		border: 1px dashed var(--faint);
		border-radius: 0.4375rem;
	}
	.extra {
		margin: 0.75rem 0 0;
		padding: 0;
		list-style: none;
		font-size: 0.8125rem;
	}
	.extra li {
		display: flex;
		gap: 0.5rem;
		margin-top: 0.25rem;
	}
	.locked {
		max-width: 26rem;
		margin-top: 0.875rem;
		padding: 0.75rem 0.875rem;
		border: 1px solid var(--amber);
		border-radius: 0.625rem;
	}
	.locked p:first-child {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
	}
	.locked :global(.field) {
		margin: 0;
	}
	.foot {
		margin: 1rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
