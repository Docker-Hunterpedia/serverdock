<script lang="ts">
	// PREVIEW (phase 3, D1): update several servers, one group after the other.
	import { tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import { DAYS, SERVERS, ZONES, byId, checksFor, groups, hour, plan, reset, restarts, retry, run, schedule, skip, startNow, stop, windowText, type State } from '../../../../../lib/preview/fleet/rollout.svelte';

	let risk: RiskDialog | undefined = $state();
	let log: Dialog | undefined = $state();
	let top: HTMLElement | undefined = $state();
	const order = $derived(groups());
	const remote = $derived(SERVERS.filter((s) => s.id !== 'local' && plan.chosen.includes(s.id)));
	const first = $derived(order[0]?.[0]);
	const count = $derived(plan.chosen.length);
	const many = $derived(count === 1 ? '1 server' : `${count} servers`);
	const windowBad = $derived(plan.window && plan.from === plan.to);
	const names = (ids: string[]) => ids.map((id) => byId(id).name).join(' and ');
	const done = $derived(run.rows.filter((r) => r.state === 'Done').length);
	const moving = $derived(run.rows.filter((r) => r.state === 'Updating' || r.state === 'Restarting' || r.state === 'Checking').map((r) => r.id));

	const headline = $derived(
		run.phase === 'scheduled' ? 'Waiting for the time window'
		: run.phase === 'running' ? `Updating ${names(moving)}`
		: run.phase === 'stopping' ? `Stopping after ${names(moving)}`
		: run.phase === 'stopped' ? 'Stopped by you'
		: run.phase === 'failed' ? `Stopped: ${byId(run.failed || 'local').name} failed`
		: done === run.rows.length ? 'All updated' : `Finished: ${done} of ${run.rows.length} updated`
	);

	async function focusTop() {
		await tick();
		top?.focus();
	}
	async function start() {
		if (!count || windowBad) return;
		const ok = await risk?.ask({
			title: plan.window ? `Plan the update of ${many}?` : `Update ${many} now?`,
			happens: `${plan.window ? `It starts ${windowText()}.` : 'It starts now.'} If one server fails, no more are started.`,
			keeps: plan.docker ? 'Docker is updated too, so every app on a server restarts when its turn comes.' : 'Docker is not updated, so apps keep running unless their server restarts.',
			lines: order.map((g, i) => `${i + 1}. ${names(g)}`),
			confirm: plan.window ? `Plan update of ${many}` : `Update ${many}`
		});
		if (!ok) return;
		schedule();
		void focusTop();
	}
	function act(f: () => void) {
		f();
		void focusTop();
	}
	const icon: Partial<Record<State, 'ok' | 'error' | 'info'>> = { Done: 'ok', Failed: 'error', Updating: 'info', Restarting: 'info', Checking: 'info' };
</script>

{#if run.phase === 'plan'}
	<Card id="servers" title="Choose servers" landmark={false}>
		<ResponsiveTable
			caption="Servers and their waiting updates"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'name', label: 'Server' },
				{ key: 'n', label: 'Waiting' },
				{ key: 'sec', label: 'Security' },
				{ key: 'restart', label: 'Restart' },
				{ key: 'system', label: 'System' },
				{ key: 'checked', label: 'Last check' }
			]}
			rows={SERVERS}
			rowKey={(s) => s.id}
			rowLabel={(s) => s.name}
			empty="No server."
		>
			{#snippet cell(s, key)}
				{#if key === 'name'}<label class="chk"><input type="checkbox" bind:group={plan.chosen} value={s.id} /> <b>{s.name}</b></label>
				{:else if key === 'n'}{s.updates}
				{:else if key === 'sec'}{#if s.security}<Badge icon="high" word="{s.security} security" />{:else}None{/if}
				{:else if key === 'restart'}{s.restart ? 'Needed after' : 'Not needed'}
				{:else if key === 'system'}{s.system}
				{:else}{s.checked}{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>

	<div class="duo plan">
		<Card id="how" title="How to do it" landmark={false}>
			<div class="field">
				<label for="first">Try this server first</label>
				<select id="first" value={remote.some((s) => s.id === plan.first) ? plan.first : (first ?? '')} onchange={(e) => (plan.first = e.currentTarget.value)} disabled={!remote.length}>
					{#each remote as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
				</select>
				<p class="hint">If something is wrong with these updates, only this one is hit.</p>
			</div>
			<div class="field">
				<label for="batch">After that, how many at a time</label>
				<select id="batch" bind:value={plan.batch}>
					<option value={1}>1 server</option>
					<option value={2}>2 servers</option>
					<option value={3}>3 servers</option>
				</select>
			</div>
			<label class="chk line"><input type="checkbox" bind:checked={plan.restart} /> <span>Restart a server if it needs it</span></label>
			<label class="chk line"><input type="checkbox" bind:checked={plan.docker} /> <span>Also update Docker</span></label>
			<p class="hint under">{#if plan.docker}<StatusIcon name="warn" /> {/if}Updating Docker restarts every app on that server.</p>
			<label class="chk line"><input type="checkbox" bind:checked={plan.window} /> <span>Only start in a time window</span></label>
			{#if plan.window}
				<div class="window">
					<div class="field"><label for="day">Day</label><select id="day" bind:value={plan.day}>{#each DAYS as d (d)}<option>{d}</option>{/each}</select></div>
					<div class="field"><label for="from">From</label><select id="from" bind:value={plan.from}>{#each { length: 24 }, h (h)}<option value={h}>{hour(h)}</option>{/each}</select></div>
					<div class="field"><label for="to">To</label><select id="to" bind:value={plan.to} aria-invalid={windowBad ? 'true' : undefined}>{#each { length: 24 }, h (h)}<option value={h}>{hour(h)}</option>{/each}</select></div>
					<div class="field zone"><label for="zone">Time zone</label><select id="zone" bind:value={plan.zone}>{#each ZONES as z (z)}<option>{z}</option>{/each}</select></div>
				</div>
				{#if windowBad}<p class="error">The start and the end are the same hour. Choose another end.</p>{/if}
				<p class="hint">No server is started after the window ends. The rest wait for the next one.</p>
			{/if}
		</Card>

		<Card id="order" title="The order" landmark={false}>
			{#if order.length}
				<ol class="order">
					{#each order as g, i (g.join())}
						<li>
							<b>{names(g)}</b>
							<span class="small">
								{#if g[0] === 'local'}Always last and alone: ServerDock runs on it. While it restarts, you cannot watch or stop anything.
								{:else if i === 0}Goes first, alone. The others wait until it passes its checks.
								{:else if g.length > 1}At the same time.
								{:else}Next.{/if}
							</span>
						</li>
					{/each}
				</ol>
				<p class="note">After each server: it answers, its services run and its uptime checks are green. If not, everything stops there.</p>
			{:else}
				<p class="note">Choose at least one server.</p>
			{/if}
			<button type="button" class="primary" onclick={start} aria-disabled={!count || windowBad ? 'true' : undefined}>{plan.window ? 'Plan the update…' : 'Start the update…'}</button>
		</Card>
	</div>
{:else}
	<div class="sum" class:bad={run.phase === 'failed'}>
		<div>
			<h2 bind:this={top} tabindex="-1">
				{#if run.phase === 'failed'}<StatusIcon name="error" />{:else if run.phase === 'done'}<StatusIcon name={done === run.rows.length ? 'ok' : 'warn'} />{:else}<StatusIcon name="info" />{/if}
				{headline}
			</h2>
			<p role="status">
				{#if run.phase === 'scheduled'}Nothing has started. It starts {windowText()}.
				{:else if run.phase === 'stopping'}The server now being updated is finished. Nothing more starts.
				{:else if run.phase === 'failed'}{done} of {run.rows.length} updated. The servers marked “Not touched” are as they were.
				{:else}{done} of {run.rows.length} done.{/if}
			</p>
		</div>
		<div class="btns">
			{#if run.phase === 'scheduled'}
				<button type="button" onclick={() => act(startNow)}>Start now instead</button>
				<button type="button" onclick={() => act(reset)}>Cancel the plan</button>
			{:else if run.phase === 'running' || run.phase === 'stopping'}
				<button type="button" onclick={() => run.phase === 'running' && stop()} aria-disabled={run.phase === 'stopping' ? 'true' : undefined}>{run.phase === 'stopping' ? 'Stopping…' : 'Stop after this one'}</button>
			{:else}
				<button type="button" onclick={() => act(reset)}>Back to the plan</button>
			{/if}
		</div>
	</div>

	<ul class="servers" role="list" aria-label="Servers in this update">
		{#each run.rows as r (r.id)}
			{@const s = byId(r.id)}
			<li class:failed={r.state === 'Failed'}>
				<div class="line">
					<b>{s.name}</b>
					{#if icon[r.state]}<Badge icon={icon[r.state]} word={r.state} tone={r.state === 'Failed' ? 'strong' : 'normal'} />
					{:else}<Badge symbol="○" word={r.state} tone="dashed" />{/if}
					<span class="what">{s.updates} updates{plan.docker ? ' and Docker' : ''}{restarts(r.id) ? ', then a restart' : ''}</span>
				</div>
				{#if r.state === 'Checking' || r.state === 'Done' || r.state === 'Failed'}
					<ul class="checks" role="list" aria-label="Checks of {s.name}">
						{#each checksFor(r.id) as c, i (c)}
							{@const bad = r.state === 'Failed' && i === r.checks}
							<li>
								{#if i < r.checks}<StatusIcon name="ok" />{:else if bad}<StatusIcon name="error" />{:else}<span class="dot" aria-hidden="true"></span>{/if}
								{bad ? 'Uptime check “shop” is down' : c}<span class="sr">: {i < r.checks ? 'passed' : bad ? 'failed' : 'not checked yet'}</span>
							</li>
						{/each}
					</ul>
				{/if}
				{#if r.state === 'Failed'}
					<p>The updates are installed, but the uptime check “shop” stayed down for 5 minutes. {s.name} may need your attention.</p>
					<div class="btns">
						<button type="button" class={run.phase === 'failed' ? 'primary' : ''} onclick={() => act(retry)} disabled={run.phase !== 'failed'}>Try this server again</button>
						<button type="button" onclick={() => log?.open()}>View log</button>
						<button type="button" onclick={() => act(skip)} disabled={run.phase !== 'failed'}>Continue without it</button>
					</div>
				{/if}
			</li>
		{/each}
	</ul>
{/if}

<RiskDialog bind:this={risk} />
<Dialog bind:this={log} title={run.failed ? `Log of ${byId(run.failed).name}` : 'Log'} headingFirst wide>
	<pre class="codeblock"><code>02:04:11  reading the package list
02:04:19  installing 5 packages
02:05:02  installed
02:05:03  restarting
02:06:40  the server answers again
02:06:41  services: all running
02:06:45  uptime check "shop": HTTP 503
02:11:45  uptime check "shop": still HTTP 503, giving up</code></pre>
	<div class="actions end"><button type="button" onclick={() => log?.close()}>Close</button></div>
</Dialog>

<style>
	.plan {
		margin-top: 1.125rem;
	}
	.line.chk,
	label.line {
		display: flex;
	}
	.under {
		margin: -0.375rem 0 0.375rem 1.75rem;
	}
	.window {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 6.5rem), 1fr));
		gap: 0 0.75rem;
	}
	.zone {
		grid-column: 1 / -1;
	}
	.order {
		margin: 0 0 1rem;
		padding-left: 1.25rem;
	}
	.order li {
		padding: 0.375rem 0;
	}
	.sum {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 1rem 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.sum.bad {
		border: 2px solid var(--red);
	}
	h2 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0;
	}
	.sum p {
		margin: 0.25rem 0 0;
		color: var(--muted);
	}
	.btns {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.servers {
		margin: 0;
		padding: 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.servers > li {
		padding: 0.875rem 1.25rem;
		border-bottom: 1px solid var(--line);
	}
	.servers > li:last-child {
		border-bottom: 0;
	}
	.servers > li.failed {
		box-shadow: inset 3px 0 0 var(--red);
	}
	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.75rem;
	}
	.line b {
		min-width: 6.5rem;
	}
	.what {
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.checks {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem 1.25rem;
		margin: 0.5rem 0 0;
		padding: 0;
		list-style: none;
		font-size: 0.8125rem;
	}
	.checks li {
		display: flex;
		align-items: center;
		gap: 0.375rem;
	}
	.dot {
		width: 0.875rem;
		height: 0.875rem;
		border: 1.5px dashed var(--field);
		border-radius: 50%;
	}
	.failed p {
		margin: 0.5rem 0 0.75rem;
	}
	pre {
		white-space: pre-wrap;
	}
	.end {
		justify-content: flex-end;
	}
</style>
