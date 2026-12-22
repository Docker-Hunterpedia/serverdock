<script lang="ts">
	// A service's General tab: what runs now, where it is reached, its containers, then usage and image updates.
	import { onDestroy, tick } from 'svelte';
	import Card from '../../../../../../lib/Card.svelte';
	import DomainState from '../../../../../../lib/DomainState.svelte';
	import StateBadge from '../../../../../../lib/StateBadge.svelte';
	import StatusIcon from '../../../../../../lib/StatusIcon.svelte';
	import UpdateCard from '../../../../../../lib/UpdateCard.svelte';
	import UsageCard from '../../../../../../lib/UsageCard.svelte';
	import { COMPOSE_APPLIED_URL } from '../../../../../../lib/databases';
	import { cpu, execCommand, mem, psCommand, roleWord, safeName, uptime } from '../../../../../../lib/runtime';
	import { METRICS_TEXT } from '../../../../../../lib/servers';
	import { useService } from '../../../../../../lib/servicectx.svelte';
	import { SEC6_DOCS_URL, appAddress, breakable, healthText, pendingText, servicePath, sharesPanelText, strategyConsequence, strategyWord } from '../../../../../../lib/services';
	import { absolute } from '../../../../../../lib/time';

	const ctx = useService();
	const svc = $derived(ctx.service!);
	const rt = $derived(ctx.runtime);
	const live = $derived(ctx.live);
	const liveC = $derived(rt?.containers.find((c) => c.role === 'live'));
	const remote = $derived(!!svc.server && svc.server !== 'local');
	const domains = $derived(svc.domains);
	const clock = (iso: string) => (Number.isNaN(Date.parse(iso)) ? 'unknown' : new Date(iso).toISOString().slice(11, 16) + ' UTC');
	const sec6 = $derived(svc?.warnings.find((w) => w.code === 'shares_panel_address'));
	const pending = $derived(pendingText(svc?.pending_changes));
	const forced = $derived(svc.strategy !== 'stop_first' && (svc.volumes ?? []).some((m) => !m.read_only) && (svc.effective_strategy ?? 'stop_first') === 'stop_first');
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

{#if !ctx.loadError}
	<div class="row three">
		<Card landmark={false} subpage id="c-running" title="Running now" testid="card-running">
			{#snippet actions()}{#if rt}<span class="when">read <time datetime={rt.sampled_at}>{clock(rt.sampled_at)}</time></span>{/if}{/snippet}
			{#if live}
					<dl class="kv">
						<dt>Live</dt>
						<dd><strong>#{live.number}</strong> · <StateBadge state={svc.state} /><span class="sl">since {absolute(live.finished_at || live.created_at)}</span></dd>
						<dt>Image</dt>
						<dd><code>{#each breakable(live.image_ref ?? '') as part, i (i)}{part}<wbr />{/each}</code></dd>
						{#if live.repo_digest}<dt>Digest</dt><dd><code>{live.repo_digest}</code></dd>{/if}
						<dt>Up</dt>
						{#if liveC?.started_at}
							<dd><strong>{uptime(liveC.started_at, rt!.sampled_at)}</strong><span class="sl">since {clock(liveC.started_at)}</span></dd>
						{:else}
							<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">{ctx.runtimeFailed ? 'Docker could not be asked just now' : rt ? 'not read from Docker' : 'reading…'}</span></dd>
						{/if}
						<dt>Restarts</dt>
						{#if liveC?.restart_count !== undefined && liveC.restart_count !== null}
							<dd><strong>{liveC.restart_count}</strong><span class="sl">since this deploy's container was created</span></dd>
						{:else}
							<dd><span aria-hidden="true">◌</span> Unknown</dd>
						{/if}
						{#if svc.metrics !== 'not_available'}
						<dt>CPU</dt>
						{#if rt?.cpu_pct !== undefined && rt.cpu_pct !== null}
							<dd><strong>{cpu(rt.cpu_pct)}</strong><span class="sl">of one core</span></dd>
						{:else}
							<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">no sample in the last minute yet</span></dd>
						{/if}
						<dt>Memory</dt>
						{#if rt?.mem_bytes !== undefined && rt.mem_bytes !== null}
							<dd>
								<strong>{mem(rt.mem_bytes)}</strong>{#if rt.mem_limit_bytes}<span class="sl">/ {mem(rt.mem_limit_bytes)} limit</span>
									<meter class="bar" aria-hidden="true" min="0" max={rt.mem_limit_bytes} value={Math.min(rt.mem_bytes, rt.mem_limit_bytes)}></meter>{/if}
							</dd>
						{:else}
							<dd><span aria-hidden="true">◌</span> Unknown<span class="sl">no sample in the last minute yet{rt?.mem_limit_bytes ? `. Limit ${mem(rt.mem_limit_bytes)}` : ''}</span></dd>
						{/if}
						{/if}
					</dl>
					{#if svc.metrics === 'not_available'}<p class="hint" data-testid="metrics-na"><span aria-hidden="true">◌</span> {METRICS_TEXT}</p>{/if}
				<div class="cardtext">
					{#if svc.state === 'missing'}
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
			{:else}
				<div class="cardtext">
					<p>Nothing is running: this service has no live version yet.</p>
					{#if svc.git}<p class="hint">Next deploy builds <code>{svc.git.branch}</code> from git.</p>{:else}<p class="hint">Next deploy uses <code>{svc.image_ref}</code>.</p>{/if}
				</div>
			{/if}
			{#if pending}<p class="hint" data-testid="pending-changes"><span aria-hidden="true">○</span> {pending}</p>{/if}
		</Card>

		<Card landmark={false} id="c-traffic" title="Traffic" testid="card-traffic">
			<dl class="kv">
				<dt>Address</dt>
				<dd>
					{#each domains ?? [] as d (d.name)}<a href="https://{d.name}" target="_blank" rel="noopener noreferrer">{d.unicode || d.name}<span class="sr"> (opens the app)</span></a><span class="sl"><DomainState domain={d} /></span>{/each}
					{#if svc.public_port}<code>{appAddress(svc.public_port)}</code><span class="sl">Plain HTTP, public port</span>{:else if !domains?.length}Not exposed: the app has no public port{svc.container_port ? '' : ' and listens on no port'}. <a href="{servicePath(svc)}/domains">Add a domain</a>{/if}
				</dd>
				<dt>Health check</dt>
				<dd>{healthText(svc)}</dd>
				<dt>Strategy</dt>
				<dd data-testid="card-strategy"><strong>{strategyWord(svc.strategy)}</strong><span class="sl">{strategyConsequence(svc.strategy)}</span><span class="sl">Drain {svc.drain_s} s · stop grace {svc.stop_grace_s} s</span></dd>
			</dl>
			<div class="cardtext">
				{#if forced}<p class="hint" data-testid="strategy-forced"><span aria-hidden="true">◆</span> The next deploy runs stop-first: a writable mount forces it.</p>{/if}
				{#if svc.route_error}
					<p class="warn" data-testid="route-error"><StatusIcon name="error" /> Route problem: {svc.route_error} <a href="{servicePath(svc)}/settings#port">Open Settings to try again</a>.</p>
				{:else if svc.public_port && svc.routes_stale}
					<p class="warn"><StatusIcon name="warn" /> The proxy may not match the saved route. <a href="{servicePath(svc)}/settings#port">Open Settings to try again</a>.</p>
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

		<Card landmark={false} id="c-runtime" title="Runtime" testid="card-runtime">
			{#snippet actions()}{#if rt}<span class="when">from Docker, <time datetime={rt.sampled_at}>{clock(rt.sampled_at)}</time></span>{/if}{/snippet}
			{#if !live}
				<p class="hint"><span aria-hidden="true">◌</span> No running container to show: this service has no live version yet.</p>
			{:else if ctx.runtimeFailed}
				<p class="hint"><span aria-hidden="true">◌</span> Unknown: ServerDock could not read the containers from Docker just now. Use Refresh to try again.</p>
			{:else if !rt}
				<p class="hint">Reading the containers…</p>
			{:else}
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
							<span class="sl">{roleWord(c.role)} · <StateBadge state={c.state} />{#if c.started_at}{' · up '}{uptime(c.started_at, rt.sampled_at)}{/if}{#if c.restart_count !== undefined && c.restart_count !== null}{' · '}{c.restart_count} {c.restart_count === 1 ? 'restart' : 'restarts'}{/if}</span>
						</li>
					{/each}
				</ul>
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
					<p class="lbl">Open a shell</p>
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
	</div>
{/if}

{#key ctx.ref}<UsageCard service={ctx.ref} />{#if ctx.live}<UpdateCard service={ctx.ref} />{/if}{/key}

<style>
	.row.three :global(.panel) {
		display: flex;
		flex-direction: column;
	}
	.row.three :global(.panel-body) {
		flex: 1;
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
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
		gap: 0.625rem;
	}
	.top,
	.cmd {
		display: flex;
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
	.cmds {
		border-top: 1px solid var(--line);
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
