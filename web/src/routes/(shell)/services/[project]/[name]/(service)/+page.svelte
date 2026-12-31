<script lang="ts">
	// A service's General tab: the live version at a glance, then how it is reached beside its container and image updates, then usage.
	import { builtHere, NO_BUILD } from '../../../../../../lib/versions';
	import { onDestroy, tick } from 'svelte';
	import StaticSite from '../../../../../../lib/StaticSite.svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import DomainState from '../../../../../../lib/DomainState.svelte';
	import StateBadge from '../../../../../../lib/StateBadge.svelte';
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import UpdateCard from '../../../../../../lib/UpdateCard.svelte';
	import ServiceReach from '../../../../../../lib/networks/ServiceReach.svelte';
	import UsageCard from '../../../../../../lib/UsageCard.svelte';
	import { isAdmin } from '../../../../../../lib/me.svelte';
	import { COMPOSE_APPLIED_URL } from '../../../../../../lib/databases';
	import { cpu, execCommand, mem, psCommand, roleWord, safeName, uptime } from '../../../../../../lib/runtime';
	import { METRICS_TEXT } from '../../../../../../lib/servers';
	import { hasShape, names, shapeWords, summary, visitorWords, visitorsServed } from '../../../../../../lib/processes';
	import { useService } from '../../../../../../lib/servicectx.svelte';
	import ServiceSettings from '../../../../../../lib/ServiceSettings.svelte';
	import KeptApp from '../../../../../../lib/KeptApp.svelte';
	import { SEC6_DOCS_URL, appAddress, breakable, isKept, servicePath, sharesPanelText, strategyWord } from '../../../../../../lib/services';
	import { absolute } from '../../../../../../lib/time';

	const ctx = useService();
	const svc = $derived(ctx.service!);
	const rt = $derived(ctx.runtime);
	const live = $derived(ctx.live);
	/** Several containers (plan 0043): every one has a row; a service with one has no list and looks as before. */
	const list = $derived(svc.instances?.length ? svc.instances : undefined);
	const several = $derived(list ? summary(list) : undefined);
	const rows = $derived((list ?? []).map((i) => ({ ...i, c: rt?.containers.find((c) => c.role === 'live' && c.instance === i.name) })));
	const others = $derived(list ? (rt?.containers.filter((c) => c.role !== 'live') ?? []) : []);
	const liveC = $derived(rt?.containers.find((c) => c.role === 'live' && (!list || c.state === 'running')));
	const remote = $derived(!!svc.server && svc.server !== 'local');
	const domains = $derived(svc.domains);
	const clock = (iso: string) => (Number.isNaN(Date.parse(iso)) ? 'unknown' : new Date(iso).toISOString().slice(11, 16) + ' UTC');
	const sec6 = $derived(svc?.warnings.find((w) => w.code === 'shares_panel_address'));
	const forced = $derived(svc.strategy !== 'stop_first' && (svc.volumes ?? []).some((m) => !m.read_only) && (svc.effective_strategy ?? 'stop_first') === 'stop_first');
	const down = $derived(several ? !several.webUp : ['exited', 'missing', 'stopped'].includes(svc.state) || liveC?.state === 'exited');
	const restarts = (n: number) => `${n} ${n === 1 ? 'restart' : 'restarts'}`;
	const health = $derived.by(() => {
		const h = svc.health;
		if (h.kind !== 'http' && h.kind !== 'tcp') return { what: 'Stays running', how: 'No port is checked.' };
		const port = `port ${svc.container_port ?? '?'}`;
		return { what: h.kind === 'http' ? `HTTP ${h.path || '/'}` : `TCP ${port}`, how: `${h.kind === 'http' ? `${port}, ` : ''}${h.passes} ${h.passes === 1 ? 'pass' : 'passes in a row'} within ${h.timeout_s} s` };
	});
	// Copy (plan 0020 D10): the status line says what happened; the text always stays selectable.
	let copied = $state('');
	let copyFailed = $state(false);
	let copyTimer: ReturnType<typeof setTimeout> | undefined;
	async function copy(text: string, what: string) {
		// Cleared first, so the same message twice is announced twice; gone after about 5 s (one timeout).
		clearTimeout(copyTimer);
		copied = '';
		copyFailed = false;
		await tick();
		try {
			await navigator.clipboard.writeText(text);
			copied = `Copied the ${what}.`;
		} catch {
			copyFailed = true;
			copied = 'Could not copy: select the text and copy it yourself.';
		}
		copyTimer = setTimeout(() => {
			copied = '';
			copyFailed = false;
		}, 5000);
	}
	onDestroy(() => clearTimeout(copyTimer));
</script>

{#if isKept(svc)}
	{#key ctx.ref}<KeptApp {svc} />{/key}
	{#if isAdmin()}{#key ctx.ref}<ServiceSettings />{/key}{/if}
{:else}
{#if svc.static}
	<StaticSite {ctx} />
{:else}
{#if !ctx.loadError}
	<Card landmark={false} subpage id="c-running" title="Live version" testid="card-running">
		{#snippet actions()}{#if rt}<span class="when">Read <time datetime={rt.sampled_at}>{clock(rt.sampled_at)}</time></span>{/if}{/snippet}
		{#if live}
			<!-- What is wrong comes first; the state itself is the badge beside the page's title. -->
			<div class="cardtext problem">
				{#if svc.last_restart?.state === 'failed'}
					<p class="warn" data-testid="restart-failed"><StatusIcon name="error" /> The last restart failed{svc.last_restart.reason ? `: ${svc.last_restart.reason}` : ''}. See Recent activity.</p>
				{/if}
				{#if several}
					{#if several.missing.length}
						<p class="warn" data-testid="state-missing"><span aria-hidden="true">◆</span> Missing: {names(several.missing)}. ServerDock cannot find {several.missing.length === 1 ? 'that container' : 'those containers'}; a restart cannot bring {several.missing.length === 1 ? 'it' : 'them'} back. {#if !ctx.noStart}<button type="button" onclick={() => ctx.redeploy?.()} aria-disabled={ctx.busy ? 'true' : undefined}>Redeploy to create {several.missing.length === 1 ? 'it' : 'them'} again</button>{/if}</p>
					{/if}
					{#if several.down.length}
						<p class="warn" data-testid="state-partly"><StatusIcon name={several.webUp ? 'warn' : 'error'} /> {several.running} of {several.of} containers run. Not running: {names(several.down)}. {visitorsServed(list!)}</p>
					{/if}
				{:else if svc.state === 'missing'}
					<p class="warn" data-testid="state-missing"><span aria-hidden="true">◆</span> ServerDock cannot find the container of the live version. Redeploy to create it again.</p>
				{:else if svc.state === 'exited'}
					<p class="warn"><StatusIcon name="error" /> The live version has exited. Restart it, or Redeploy.</p>
				{:else if svc.state === 'restarting'}
					<p class="warn"><StatusIcon name="warn" /> The live version keeps restarting. Check its health settings, or roll back.</p>
				{:else if svc.state === 'unknown' && remote}
					<p class="warn"><span aria-hidden="true">◌</span> The state is not known until {svc.server} has been checked.{#if svc.last_known_state}{' '}It was last seen as {svc.last_known_state}{#if svc.state_age_s != null}, {Math.max(1, Math.round(svc.state_age_s / 60))} min ago{/if}.{/if}</p>
				{:else if svc.state === 'unknown'}
					<p class="warn"><span aria-hidden="true">◌</span> ServerDock cannot confirm the state with Docker right now. Use Refresh to ask again.</p>
				{/if}
			</div>
			<dl class="facts">
				<div>
					<dt>Version</dt>
					<dd>#{live.number}</dd>
					<dd class="sl">live since {absolute(live.finished_at || live.created_at)}</dd>
				</div>
				<div>
					<dt>Running for</dt>
					{#if down}
						<dd>Not running</dd>
					{:else if liveC?.started_at}
						<dd>{uptime(liveC.started_at, rt!.sampled_at)}</dd>
					{:else}
						<dd class="unk"><span aria-hidden="true">◌</span> Unknown</dd>
						<dd class="sl">{ctx.runtimeFailed ? 'Docker could not be asked just now' : rt ? 'not read from Docker' : 'reading…'}</dd>
					{/if}
					{#if !list && liveC?.restart_count !== undefined && liveC.restart_count !== null}<dd class="sl">{restarts(liveC.restart_count)}</dd>{/if}
				</div>
				{#if svc.metrics !== 'not_available' && !down}
					<div>
						<dt>CPU</dt>
						{#if rt?.cpu_pct !== undefined && rt.cpu_pct !== null}
							<dd>{cpu(rt.cpu_pct)}</dd>
							<dd class="sl">of one core{list ? ', all containers together' : ''}</dd>
						{:else}
							<dd class="unk"><span aria-hidden="true">◌</span> Unknown</dd>
							<dd class="sl">no sample in the last minute</dd>
						{/if}
					</div>
					<div>
						<dt>Memory</dt>
						{#if rt?.mem_bytes !== undefined && rt.mem_bytes !== null}
							<dd>{mem(rt.mem_bytes)}</dd>
							{#if list}
								<!-- The limit is per container, the figure is their sum: one bar would compare the two. -->
								<dd class="sl">all containers together</dd>
							{:else if rt.mem_limit_bytes}
								<dd class="sl">of {mem(rt.mem_limit_bytes)} limit<meter class="bar" aria-hidden="true" min="0" max={rt.mem_limit_bytes} value={Math.min(rt.mem_bytes, rt.mem_limit_bytes)}></meter></dd>
							{:else}
								<dd class="sl">no limit set</dd>
							{/if}
						{:else}
							<dd class="unk"><span aria-hidden="true">◌</span> Unknown</dd>
							<dd class="sl">no sample in the last minute{rt?.mem_limit_bytes ? `. Limit ${mem(rt.mem_limit_bytes)}` : ''}</dd>
						{/if}
					</div>
				{/if}
			</dl>
			<p class="image"><span class="lbl">Image</span> <code>{#each breakable(live.image_ref ?? '') as part, i (i)}{part}<wbr />{/each}</code></p>
			{#if svc.metrics === 'not_available'}<p class="hint" data-testid="metrics-na"><span aria-hidden="true">◌</span> {METRICS_TEXT}</p>{/if}
		{:else}
			<div class="cardtext">
				<p>Nothing is running: this service has no live version yet.</p>
				{#if svc.git}<p class="hint">Next deploy builds <code>{svc.git.branch}</code> from git.</p>{:else if builtHere(svc.image_ref)}<p class="hint">{svc.image_ref === NO_BUILD ? "No upload has built yet. Run serverdock up in the app's folder." : 'Next deploy runs the image of the newest upload.'}</p>{:else}<p class="hint">Next deploy uses <code>{svc.image_ref}</code>.</p>{/if}
			</div>
		{/if}
	</Card>

	{#key ctx.ref}<ServiceReach project={svc.project} service={svc.name} />{/key}

	<div class="row two">
		<Card landmark={false} id="c-traffic" title="Traffic" testid="card-traffic">
			{#snippet actions()}{#if isAdmin()}<a class="edit" href="{servicePath(svc)}#part-network">Change<span class="sr"> how this service is reached and deployed</span></a>{/if}{/snippet}
			<dl class="kv">
				<dt>Address</dt>
				<dd>
					{#each domains ?? [] as d (d.name)}<a href="https://{d.name}" target="_blank" rel="noopener noreferrer">{d.unicode || d.name}<span class="sr"> (opens the app)</span></a><span class="sl"><DomainState domain={d} /></span>{/each}
					{#if svc.public_port}<code>{appAddress(svc.public_port)}</code><span class="sl">Plain HTTP, public port</span>{:else if !domains?.length}Not exposed: the app has no public port{svc.container_port || svc.git || builtHere(svc.image_ref) ? '' : ' and listens on no port'}. {#if isAdmin()}<a href="{servicePath(svc)}/domains">Add a domain</a>{:else}Adding a domain needs an administrator.{/if}{/if}
				</dd>
				<dt>Health check</dt>
				<dd><strong>{health.what}</strong><span class="sl">{health.how}</span></dd>
				<dt>Deploys</dt>
				<dd data-testid="card-strategy"><strong>{strategyWord(svc.effective_strategy ?? svc.strategy)}</strong><span class="sl">{(svc.effective_strategy ?? svc.strategy) === 'stop_first' ? 'Short downtime: the old version stops, then the new one starts.' : 'No downtime: traffic moves once the new version is healthy.'}</span></dd>
			</dl>
			<div class="cardtext">
				{#if forced}<p class="hint" data-testid="strategy-forced"><span aria-hidden="true">◆</span> A writable mount forces stop-first, whatever the settings say.</p>{/if}
				{#if svc.route_error}
					<p class="warn" data-testid="route-error"><StatusIcon name="error" /> Route problem: {svc.route_error} {#if isAdmin()}<a href="{servicePath(svc)}#port">Try again under Public port</a>.{:else}An administrator can try again.{/if}</p>
				{:else if svc.public_port && svc.routes_stale}
					<p class="warn"><StatusIcon name="warn" /> The proxy may not match the saved route. {#if isAdmin()}<a href="{servicePath(svc)}#port">Try again under Public port</a>.{:else}An administrator can try again.{/if}</p>
				{:else if svc.public_port && !svc.routes_ready}
					<p class="hint"><span aria-hidden="true">◌</span> Routes are not served yet: ServerDock is still reading the container list.</p>
				{/if}
				{#if sec6}
					<details class="why sec6" data-testid="sec6">
						<summary><StatusIcon name="warn" /> Shares the panel's address <span class="w">Why?<svg class="chev" viewBox="0 0 20 20" aria-hidden="true" focusable="false"><path d="M7 4l6 6-6 6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg></span></summary>
						<p>{sharesPanelText(sec6.message, svc.public_port ?? null)} <a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a></p>
					</details>
				{/if}
			</div>
		</Card>

		<div class="side">
		<Card landmark={false} id="c-runtime" title={list ? 'Containers' : 'Container'} testid="card-runtime">
			{#if hasShape(svc)}
				<p class="sl" data-testid="shape-saved">Set up: {shapeWords(svc)}.{#if svc.pending_changes?.some((c) => c === 'copies' || c === 'processes')}{' '}Saved, runs from the next deploy.{/if}{#if isAdmin()}{' '}<a href="{servicePath(svc)}#part-resources">Change<span class="sr"> copies and workers</span></a>{/if}</p>
			{/if}
			{#if several}<p class="count" data-testid="running-count"><strong>{several.running} of {several.of} running</strong></p>{/if}
			{#if list}
				<ul class="ctrs" role="list" data-testid="instances">
					{#each rows as r (r.name)}
						<li>
							<div class="top">
								<strong>{r.name}</strong>
								{#if safeName(r.c?.name)}<button type="button" onclick={() => copy(r.c!.name!, 'container name')}>Copy<span class="sr"> container name of {r.name}</span></button>{/if}
							</div>
							<span class="sl"><StateBadge state={r.state} />{#if r.c?.started_at && r.state === 'running'}{' · up '}{uptime(r.c.started_at, rt!.sampled_at)}{/if}{#if r.c?.restart_count !== undefined && r.c.restart_count !== null}{' · '}{restarts(r.c.restart_count)}{/if}{#if r.state !== 'running' && r.c?.last_exit_code !== undefined && r.c.last_exit_code !== null}{' · last exit code '}{r.c.last_exit_code}{/if}</span>
							{#if r.visitors}<span class="sl">{visitorWords(r.visitors)}</span>{/if}
							{#if safeName(r.c?.name)}<code class="sl">{r.c!.name}</code>{/if}
						</li>
					{/each}
					{#each others as c (c.name ?? `${c.role} ${c.instance}`)}
						<li><strong>{c.instance ?? 'web.1'}</strong> <span class="sl">{roleWord(c.role)} version · <StateBadge state={c.state} /></span></li>
					{/each}
				</ul>
				{#if ctx.runtimeFailed}<p class="hint"><span aria-hidden="true">◌</span> Uptime and restarts are unknown: Docker could not be asked just now.</p>{/if}
			{/if}
			{#if !live}
				<p class="hint"><span aria-hidden="true">◌</span> No running container to show: this service has no live version yet.</p>
			{:else if ctx.runtimeFailed}
				<p class="hint"><span aria-hidden="true">◌</span> Unknown: ServerDock could not read the containers from Docker just now. Use Refresh to try again.</p>
			{:else if !rt}
				<p class="hint">Reading the containers…</p>
			{:else}
				{#if rt.containers.length && !list}
				<ul class="ctrs" role="list">
					{#each rt.containers as c (c.name ?? c.role)}
						<li>
							<div class="top">
								{#if safeName(c.name)}
									<code>{c.name}</code>
									<button type="button" onclick={() => copy(c.name!, 'container name')}>Copy<span class="sr"> container name {c.name}</span></button>
								{:else}
									<span class="hint"><span aria-hidden="true">◌</span> Name not confirmed</span>
								{/if}
							</div>
							{#if rt.containers.length > 1}<span class="sl">{roleWord(c.role)} · <StateBadge state={c.state} />{#if c.started_at && c.state === 'running'}{' · up '}{uptime(c.started_at, rt.sampled_at)}{/if}{#if c.restart_count !== undefined && c.restart_count !== null}{' · '}{restarts(c.restart_count)}{/if}</span>{/if}
						</li>
					{/each}
				</ul>
				{/if}
				{#if live.repo_digest}<div><p class="lbl">Image digest</p><code class="digest">{live.repo_digest}</code></div>{/if}
				{#if rt.note}<p class="hint"><span aria-hidden="true">◌</span> {rt.note}</p>{/if}
				<details class="cmds">
					<summary>Commands for the server</summary>
				{#if psCommand(svc.project)}
				<div class="cmdbox">
					<p class="lbl">Every container of project {svc.project}</p>
					<div class="cmd"><code>{psCommand(svc.project)}</code><button type="button" onclick={() => copy(psCommand(svc.project), 'list command')}>Copy<span class="sr"> list command for project {svc.project}</span></button></div>
				</div>
				{/if}
				<div class="cmdbox">
					<p class="lbl">Open a shell{list && liveC?.instance ? ` (in ${liveC.instance})` : ''}</p>
					{#if safeName(liveC?.name) && liveC?.state === 'running'}
						<div class="cmd"><code>{execCommand(liveC.name)}</code><button type="button" onclick={() => copy(execCommand(liveC.name!), 'shell command')}>Copy<span class="sr"> shell command</span></button></div>
						<p class="sl">Run it on the server over ssh. It is not recorded in ServerDock's audit log. If the image has no <code>sh</code>, try <code>bash</code>.</p>
					{:else}
						<p class="hint"><span aria-hidden="true">◌</span> No running container to open a shell in.</p>
					{/if}
				</div>
				<div class="cmdbox">
					<p class="lbl">From a Compose file?</p>
					<p class="sl">ServerDock does not run <code>docker compose</code>: it makes each Compose service a ServerDock service. So <code>docker compose ps</code> finds nothing here, and <code>docker compose up</code> would start a second copy that ServerDock does not manage. <a href={COMPOSE_APPLIED_URL} target="_blank" rel="noopener noreferrer">How Compose files are applied (opens GitHub)</a></p>
				</div>
				</details>
				<p class="sr" role="status">{copyFailed ? '' : copied}</p>
				{#if copyFailed}<p class="sl" role="alert">{copied}</p>{:else if copied}<p class="sl" aria-hidden="true">{copied}</p>{/if}
			{/if}
		</Card>
		{#if live}{#key ctx.ref}<UpdateCard service={ctx.ref} />{/key}{/if}
		</div>
	</div>
{/if}

{#key ctx.ref}<UsageCard service={ctx.ref} />{/key}
{/if}
<!-- What is set up, under what runs (plan 0051 D4). -->
{#if isAdmin()}
	{#key ctx.ref}<ServiceSettings />{/key}
{:else if !svc.static || svc.static.dir.startsWith('/')}
	<p><a href="{servicePath(svc)}/jobs">Jobs and commands</a></p>
{/if}
{/if}

<style>
	.row.two > :global(*) {
		flex: 1 1 22rem;
		min-width: 0;
	}
	.side {
		display: flex;
		flex-direction: column;
	}
	.side > :global(.panel:last-child) {
		flex: 1;
	}
	.row.two :global(.panel-body) {
		display: grid;
		/* long names wrap instead of widening the column */
		grid-template-columns: minmax(0, 1fr);
		gap: 0.75rem;
		overflow-wrap: anywhere;
	}
	.facts {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(9.5rem, 100%), 1fr));
		gap: 1rem 1.5rem;
		margin: 0;
	}
	.facts dt {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.facts dd {
		margin: 0;
	}
	.facts dt + dd {
		font-size: 1.375rem;
		font-weight: 600;
		line-height: 1.4;
	}
	.facts dt + dd.unk {
		font-size: 1rem;
		line-height: 2;
	}
	.problem:not(:has(p)) {
		display: none;
	}
	.problem {
		margin-bottom: 1.125rem;
		padding: 0.625rem 0.875rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
	}
	.image {
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.75rem;
		align-items: baseline;
		margin: 1rem 0 0;
		padding-top: 0.75rem;
		border-top: 1px solid var(--line);
	}
	.image .lbl {
		margin: 0;
		color: var(--muted);
		font-weight: 400;
		font-size: 0.8125rem;
	}
	.image code,
	.digest {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.edit {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-size: 0.875rem;
	}
	.when {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.sl {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.bar {
		display: block;
		width: 100%;
		height: 0.5rem;
		margin-top: 0.25rem;
	}
	.why {
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		padding: 0 0.75rem;
	}
	.why summary {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.why .w {
		margin-left: auto;
		color: var(--muted);
		text-decoration: underline;
		text-underline-offset: 3px;
		font-weight: 500;
	}
	.why p {
		margin: 0 0 0.75rem;
	}
	.ctrs {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.625rem;
	}
	.top,
	.cmd {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
		justify-content: space-between;
	}
	.top code,
	.cmd code {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.lbl {
		margin: 0 0 0.25rem;
		font-weight: 600;
		font-size: 0.875rem;
	}
	.cmdbox {
		margin: 0;
	}
	.cmds summary {
		min-height: var(--target);
		padding-top: 0.5rem;
		font-weight: 600;
	}
	.cmdbox + .cmdbox {
		margin-top: 1rem;
	}
	.why .w {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
	}
	.chev {
		width: 1rem;
		height: 1rem;
	}
	details[open] .chev {
		transform: rotate(90deg);
	}
</style>
