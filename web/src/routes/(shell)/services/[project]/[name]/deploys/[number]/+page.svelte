<script lang="ts">
	import Empty from '../../../../../../../lib/Empty.svelte';
	import { howLong } from '../../../../../../../lib/volumes';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	import Mark from '../../../../../../../lib/Mark.svelte';
	// The Deploy detail page (plan 0004 step 14): what a deploy did, its stages, the pull's
	// progress, the container log and the actions that apply. While the deploy runs and
	// the page is visible it asks deploys.get every 2 s (5 s once a pull has run 2 minutes);
	// the polling lives in DeployWatch. Polling never moves focus; one status region
	// announces stage changes and success, one alert announces a failure, once.
	import { FOLDER_REASON, isAdmin, me, usesServerFolder } from '../../../../../../../lib/me.svelte';
	import { memoryWarnings, getService } from '../../../../../../../lib/services';
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, tick, untrack } from 'svelte';
	import Alerts from '../../../../../../../lib/Alerts.svelte';
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import { arriveAt } from '../../../../../../../lib/arrive';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import FailedDeploy from '../../../../../../../lib/FailedDeploy.svelte';
	import GuideLink from '../../../../../../../lib/GuideLink.svelte';
	import { docUrl } from '../../../../../../../lib/site';
	import RunOutput from '../../../../../../../lib/RunOutput.svelte';
	import PageHeading from '../../../../../../../lib/PageHeading.svelte';
	import { ApiError, changedSince, runAction, signedOutReason } from '../../../../../../../lib/api';
	import { DeployWatch } from '../../../../../../../lib/deploywatch.svelte';
	import { fromWords, loweredLines, notUsedLines } from '../../../../../../../lib/configfile';
	import { takeCreated, type Created } from '../../../../../../../lib/flow.svelte';
	import {
		KIND_WORDS,
		breakable,
		SEC6_DOCS_URL,
		appSafetyText,
		cancelDeploy,
		cancelReason,
		canRollBackTo,
	cannotStart,
		deployPath,
		deployResult,
		isUnfinished,
		mutationMessage,
		newContainerText,
		pullText,
		servicePath,
		sharesPanelText,
		splitLog,
		stageLabel,
		stageView,
		strategyConsequence,
		strategyWord,
		tailLines,
		triggeredBy,
		currentStage,
		isRetrying,
		hasStarted,
		sentence,
		supersededText
	} from '../../../../../../../lib/services';
	import type { QueuedDeploy } from '../../../../../../../lib/services';
	import { rollbackSpec } from '../../../../../../../lib/rollback';
	import { LOCKED_REFUSAL } from '../../../../../../../lib/lock';
	import { runMark, took } from '../../../../../../../lib/tasks';
	import { absolute } from '../../../../../../../lib/time';

	const project = $derived(page.params.project ?? '');
	const name = $derived(page.params.name ?? '');
	const number = $derived(Number(page.params.number));
	const ref = $derived(`${project}/${name}`);

	const watch = new DeployWatch();
	let alerts: Alerts | undefined = $state();
	let dialog: ConfirmDialog | undefined = $state();
	let output: RunOutput | undefined = $state();
	let busy = $state(false);
	let fullLog = $state(false);

	// What "Create and deploy" just stored for this deploy, taken once per deploy: the
	// page reacts to a change of the address (another deploy of the same page), so a
	// notice or warning of one deploy is never shown for another or twice.
	let lastKey = `${page.params.project}/${page.params.name}#${page.params.number}`;
	let just: Created | undefined = $state(takeCreated(`${page.params.project}/${page.params.name}`, Number(page.params.number)));
	const warnings = $derived(just?.warnings ?? []);

	let opened = '';
	$effect(() => {
		const key = `${ref}#${number}`;
		untrack(() => {
			if (key === opened) return;
			opened = key;
			if (key !== lastKey) {
				lastKey = key;
				just = takeCreated(ref, number);
			}
			fullLog = false;
			busy = false;
			watch.focusHeading = () => document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
			if (Number.isInteger(number) && number >= 1) watch.open(ref, number);
			else {
				watch.destroy();
				watch.notFound = true;
				watch.loading = false;
			}
		});
	});

	// Hidden: no polling and no announcement. Visible again: refreshed first, then announced.
	$effect(() => {
		const onVisibility = () => watch.setVisible(document.visibilityState !== 'hidden');
		document.addEventListener('visibilitychange', onVisibility);
		return () => document.removeEventListener('visibilitychange', onVisibility);
	});
	onDestroy(() => watch.destroy());
	beforeNavigate(() => dialog?.close());

	const d = $derived(watch.data?.deploy);
	// The service is asked once: beside a folder of the server a member has no rollback, and an app
	// that was moved, or is held after a restore, is not started from here.
	let folder = $state(false);
	let noStart = $state(false);
	let stopped = $state(false);
	let locked = $state(false);
	$effect(() => {
		const of = ref;
		folder = noStart = stopped = locked = false;
		getService(of).then((s) => {
			if (of !== ref) return;
			folder = !isAdmin() && usesServerFolder(s);
			noStart = cannotStart(s, isAdmin());
			locked = !!s.lock;
			stopped = !!s.stop && s.state !== 'stop_failed'; // a Stop that failed: it still runs
		}, () => {});
	});
	const unfinished = $derived(d ? isUnfinished(d.status) : false);
	const result = $derived(d ? deployResult(d, watch.previous === 0) : undefined);
	const reason = $derived(watch.data ? cancelReason(watch.data, watch.cancelAsked) : null);
	const staleWhy = 'The status is unknown right now: this page could not reach the server. Use Check again.';
	const stage = $derived(watch.data ? currentStage(watch.data) : '');
	const pulling = $derived(!!watch.data && unfinished && d?.stage === 'pull' && watch.data.stages.find((s) => s.stage === 'pull')?.state === 'running');
	const safety = $derived(d && watch.data ? appSafetyText(d, watch.previous, hasStarted(watch.data), stopped) : undefined);
	/** What is shown may be out of date: nothing on the page can be acted on until the server answers again. */
	const stale = $derived(watch.unknown || !!watch.refused);
	const retrying = $derived(watch.data?.stages.find((s) => isRetrying(s)));
	/** How long an upgrade's copy of the data has run, as of the last answer: the server says no percentage, so none is shown. */
	const converting = $derived.by(() => {
		const s = unfinished ? watch.data?.stages.find((x) => x.stage === 'convert' && x.state === 'running') : undefined;
		return s?.started_at ? howLong(Date.now() - Date.parse(s.started_at)) : undefined;
	});
	const strategy = $derived(d?.strategy || 'blue_green');
	const cfg = $derived(watch.data?.config ?? undefined);
	const file = $derived(watch.data?.config_file ?? undefined);
	const logParts = $derived(watch.log.kind === 'text' ? splitLog(watch.log.log.text ?? '') : undefined);
	// A link to the log arrives once the card shows what there is, also that nothing was kept (plan 0069, D7).
	let arrivedAt = '';
	$effect(() => {
		const at = `${ref}#${d?.number}`;
		if (unfinished || watch.log.kind === 'none' || watch.log.kind === 'loading' || arrivedAt === at) return;
		arrivedAt = at;
		arriveAt('log');
	});

	async function say(error: string) {
		watch.status = '';
		watch.alert = error;
		await tick();
		alerts?.focus(); // an action the user took failed: the summary is read and reachable
	}

	async function fail(e: unknown) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) {
			await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			return;
		}
		await say(mutationMessage(e));
	}

	async function cancel() {
		if (!d || busy || reason || stale) return;
		const forRef = ref;
		const n = number;
		busy = true;
		watch.alert = null;
		void watch.announce('Cancel request sent, waiting for the answer…');
		try {
			const out = await cancelDeploy(forRef, n);
			if (forRef !== ref || n !== number) return;
			if (out.status === 'cancelling') {
				watch.cancelAsked = true;
				void watch.announce('Cancel requested. The deploy stops at its next safe point.');
			} else {
				watch.status = '';
			}
			await watch.refresh(); // the refresh says "cancelled" when the deploy has ended
		} catch (e) {
			if (forRef === ref && n === number) await fail(e);
		} finally {
			busy = false;
		}
	}

	async function redeploy(why?: string) {
		if (!d || busy || stale) return;
		if (locked) return void say(LOCKED_REFUSAL);
		const forRef = ref;
		const forNumber = number;
		// Redeploy always reuses the service's live deploy: ask again first, so the dialog names the one that is live now.
		busy = true;
		const fresh = await watch.refresh();
		busy = false;
		if (forRef !== ref || forNumber !== number) return; // another deploy was opened meanwhile: say nothing about this one
		if (!fresh) {
			await say('Could not check which version is live, so nothing was started. Use Check again, then try again.');
			return;
		}
		const cur = watch.data?.deploy;
		if (!cur || !cur.active) {
			await say(`Deploy #${number} is no longer the live version, so Redeploy was not started. Redeploy it from the service page.`);
			return;
		}
		// A static site has no container and no strategy; if the service cannot be read, the usual words stay.
		const read = await getService(forRef).catch(() => undefined);
		const site = !!read?.static;
		if (forRef !== ref) return;
		const ok = await dialog?.ask({
			title: `Redeploy ${forRef}?`,
			lines: [
				...(why ? [why] : []),
				`Redeploys the live version of ${forRef}: deploy #${cur.number} (${cur.image_ref}). It starts a new deploy that reuses that exact image with its settings${site ? '' : ', in a fresh container'}. Nothing is pulled again.`,
				site ? 'The old files keep being served until the new ones are ready.' : strategyConsequence(cur.strategy || 'blue_green')
			],
			warnings: memoryWarnings(read),
			confirm: 'Redeploy'
		});
		if (!ok || forRef !== ref) return;
		let changed = '';
		const send = () =>
			runAction<QueuedDeploy>('services.redeploy', { service: forRef, deploy: cur.number }).catch((e) => {
				changed = changedSince(e);
				throw e;
			});
		await queue('Redeploy request sent, waiting for the answer…', send, forRef);
		// Another version went live meanwhile: read again, and ask again or say that this deploy is not the live one.
		if (changed && forRef === ref && forNumber === number) await redeploy(changed);
	}

	async function rollBack() {
		if (!d || busy || stale) return;
		if (locked && !isAdmin()) return void say(LOCKED_REFUSAL);
		const forRef = ref;
		const cur = d;
		const spec = await rollbackSpec(forRef, cur, 'blue_green');
		if (forRef !== ref) return;
		const ok = await dialog?.ask(spec);
		if (!ok || forRef !== ref) return;
		await queue('Rollback request sent, waiting for the answer…', () => runAction<QueuedDeploy>('services.rollback', { service: forRef, to: cur.number }), forRef);
	}

	/** Queues the work, then opens the new deploy's page: it is queued, not done. */
	async function queue(label: string, run: () => Promise<QueuedDeploy>, forRef: string) {
		busy = true;
		watch.alert = null;
		void watch.announce(label);
		try {
			const q = await run();
			if (forRef !== ref) return;
			await goto(deployPath(project, name, q.deploy));
		} catch (e) {
			if (forRef === ref) await fail(e);
		} finally {
			busy = false;
		}
	}

	function toggleFull() {
		fullLog = !fullLog;
		void watch.announce(fullLog ? 'Full log shown.' : 'Last 40 lines shown.');
	}

	function skipLog(e: MouseEvent) {
		e.preventDefault();
		document.getElementById('show-full-log')?.focus();
	}
</script>

<svelte:head>
	<title>{watch.notFound ? 'Deploy not found' : `Deploy #${page.params.number}`} · {ref} · ServerDock</title>
</svelte:head>

<ConfirmDialog bind:this={dialog} />
<RunOutput bind:this={output} />

{#if watch.notFound}
	<Empty>
		<PageHeading>Deploy not found</PageHeading>
		<p>There is no deploy #{page.params.number} of <a href={servicePath({ project, name })}>{ref}</a>. The service may have been deleted.</p>
		<p><a class="button" href="/services">Back to Services</a></p>
	</Empty>
{:else}
	<nav aria-label="Breadcrumb">
		<ol class="crumbs onbar" role="list">
			<li><a href="/projects">Projects</a></li>
			<li><a href={servicePath({ project, name })}>{ref}</a></li>
			<li><span aria-current="page">Deploy #{page.params.number}</span></li>
		</ol>
	</nav>
	<div class="head">
		<div>
			<PageHeading>
				Deploy #{page.params.number}
				{#if !watch.loading || watch.unknown}
					<span data-testid="deploy-status">
						{#if watch.unknown || !result}<Badge symbol="◌" word="Unknown" tone="dashed" />{:else}<Badge symbol={result.symbol} icon={result.icon} word={result.word} tone={d?.status === 'failed' ? 'strong' : 'normal'} />{/if}
					</span>
				{/if}
			</PageHeading>
			{#if d}<p class="sub">{KIND_WORDS[d.kind] ?? d.kind} · {strategyWord(strategy)} · created {absolute(d.created_at)}</p>{/if}
		</div>
		<div class="actions" data-vanishes>
			{#if d && !unfinished && !noStart}
				{#if d.active}
					<button type="button" data-testid="redeploy" onclick={() => redeploy()} aria-disabled={busy || stale || locked ? 'true' : undefined} aria-describedby={stale ? 'act-stale' : locked ? 'act-locked' : undefined}>Redeploy</button>
				{/if}
				{#if canRollBackTo(d) && !folder}
					<button type="button" data-testid="rollback" onclick={rollBack} aria-disabled={busy || stale || (locked && !isAdmin()) ? 'true' : undefined} aria-describedby={stale ? 'act-stale' : locked && !isAdmin() ? 'act-locked' : undefined}>Roll back to #{d.number}</button>
				{/if}
			{/if}
			{#if d?.status === 'failed'}<GuideLink href={docUrl('guides/why-a-deploy-failed/')} about="why a deploy failed" />{/if}
		</div>
	</div>

	{#if just}
		<p class="note">This deploy was just queued and runs in the background.</p>
		{#if just.applied === false}
			<div class="banner" data-testid="not-applied">
				<p><StatusIcon name="warn" /> {just.notice || 'Saved, but not applied yet: the public port is not being served yet.'}</p>
			</div>
		{/if}
	{/if}
	{#each warnings as w (w.code)}
		<div class="banner">
			<p>
				<StatusIcon name="warn" />
				{w.code === 'shares_panel_address' ? sharesPanelText(w.message, just?.port ?? null) : w.message}
				{#if w.code === 'shares_panel_address'}<a href={SEC6_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about this (opens GitHub)</a>{/if}
			</p>
		</div>
	{/each}

	<Alerts error={watch.alert} status={watch.status} bind:this={alerts} />

	{#if watch.refused}
		<p class="unknown-note" data-testid="status-refused"><StatusIcon name="error" /> The server refused to show this deploy: {watch.refused} This page does not ask again.</p>
	{:else if watch.unknown || (!d && !watch.loading)}
		<div data-vanishes>
			<p class="unknown-note" data-testid="status-unknown"><span aria-hidden="true">◌</span> Status unknown: could not reach the server.{#if d}{' '}What is shown below may be out of date.{/if}</p>
			<p class="hint">This page asks again by itself while it is open; you can also ask now.</p>
			<p><button type="button" data-testid="check-again" onclick={() => void watch.refresh(true)}>Check again</button></p>
		</div>
	{:else if !d}
		<p class="note">Loading the deploy…</p>
	{/if}

	{#if d && watch.data && safety}
		{#if d.status === 'failed'}
			{#key `${ref}#${d.number}`}<FailedDeploy data={watch.data} {project} {name} {stale} {staleWhy} announce={(t) => watch.announce(t)} {say} hasOutput={!unfinished && !!logParts?.output.trim()} />{/key}
		{/if}
		<div class="row">
		<Card id="what" title="What happened" testid="what-happened">
			<dl class="kv">
				<dt>Result</dt>
				<dd data-testid="deploy-result"><Mark symbol={result?.symbol} icon={result?.icon} /> {result?.word}</dd>
				<dt>Your app</dt>
				<dd data-testid="app-safety"><Mark symbol={safety.symbol} icon={safety.icon} /> {safety.text}</dd>
				<dt>New container</dt>
				<dd data-testid="new-container">{newContainerText(watch.data)}</dd>
				{#if d.status === 'superseded'}
					<dt>Reason</dt>
					<dd data-testid="deploy-reason">{supersededText(watch.data)}</dd>
				{:else if d.status !== 'failed' && d.reason && d.status !== 'cancelled'}
					<dt>Reason</dt>
					<dd data-testid="deploy-reason">{sentence(d.reason)}</dd>
				{:else if d.status === 'cancelled'}
					<dt>Reason</dt>
					<dd data-testid="deploy-reason">It was cancelled.</dd>
				{/if}
			</dl>
			<div class="cardtext">
			{#if retrying && unfinished}
				<p class="warn" data-testid="waiting-retry"><span aria-hidden="true">○</span> {stageLabel(retrying.stage)} did not succeed and is waiting to retry. The reason is in the stage list below.</p>
			{/if}
			</div>
		</Card>

		<Card landmark={false} id="this" title="This deploy" testid="this-deploy">
			<dl class="kv wide">
				<dt>Kind</dt>
				<dd>{KIND_WORDS[d.kind] ?? d.kind}</dd>
				<dt>Image</dt>
				<dd><code>{#each breakable(d.image_ref || 'unknown') as part, i (i)}{part}<wbr />{/each}</code></dd>
				{#if d.repo_digest}<dt>Digest</dt><dd><code>{d.repo_digest}</code></dd>{/if}
				{#if d.image_id}<dt>Image ID</dt><dd><code>{d.image_id}</code></dd>{/if}
				<dt>Strategy</dt>
				<dd>{strategyWord(strategy)}{cfg?.strategy_forced ? ' (forced by a writable mount)' : ''}</dd>
				<dt>Environment</dt>
				<dd data-testid="deploy-env">{#if cfg?.env_version}Version {cfg.env_version} (names only; values are never shown here){:else}None: this deploy ran with no variables of its own.{/if}</dd>
				{#if cfg?.file_version}<dt>Config files</dt><dd>Version {cfg.file_version}</dd>{/if}
				{#if file}
					<dt class="from-file">From {fromWords(file)}</dt>
					<dd class="from-file" data-testid="deploy-config-file">
						{#if file.lost}The file can no longer be read. Build again.{:else if !file.keys?.length && !file.not_used?.length}No setting{:else}
							<ul>{#each file.keys as key (key)}<li><code>{key}</code></li>{/each}</ul>
							{#each [...loweredLines(file), ...notUsedLines(file)] as line (line)}<p>{line}</p>{/each}
						{/if}
					</dd>
				{/if}
				<dt>Memory limit</dt>
				<dd data-testid="deploy-memory">{!cfg ? 'Not recorded for this deploy' : cfg.memory_mb ? `${cfg.memory_mb.toLocaleString('en-US')} MB` : 'No limit'}</dd>
				<dt>CPU limit</dt>
				<dd data-testid="deploy-cpus">{!cfg ? 'Not recorded for this deploy' : cfg.cpus_milli ? `${cfg.cpus_milli / 1000} ${cfg.cpus_milli === 1000 ? 'CPU' : 'CPUs'}` : 'No limit'}</dd>
				<dt>No new privileges</dt>
				<dd data-testid="deploy-nnp">{!cfg ? 'Not recorded for this deploy' : cfg.no_new_privileges ? 'On' : 'Off'}</dd>
				<dt>Mounts</dt>
				<dd data-testid="deploy-mounts">
					{#if cfg?.mounts?.length}
						<ul class="mounts">{#each cfg.mounts as m, i (i)}<li><code>{m.source}</code>{m.kind === 'bind' ? ' (bind)' : ''} at <code>{m.target}</code>, {m.read_only ? 'read-only' : 'read-write'}</li>{/each}</ul>
					{:else if !cfg}Not recorded for this deploy{:else}None{/if}
				</dd>
				<dt>Triggered by</dt>
				<dd data-testid="deploy-by">{triggeredBy(d, me.username) === 'you' ? 'You' : triggeredBy(d, me.username)}</dd>
				<dt>Created</dt>
				<dd>{absolute(d.created_at)}</dd>
				{#if d.started_at}<dt>Started</dt><dd>{absolute(d.started_at)}</dd>{/if}
				{#if d.finished_at}<dt>Finished</dt><dd>{absolute(d.finished_at)}</dd>{/if}
			</dl>
		</Card>
		</div>

		<section aria-labelledby="h-stages" class="stack">
			<h2 id="h-stages" class="sr">Stages</h2>
			{#if d.status === 'queued' && watch.data.waits_for_build}
				{const ahead = $derived(watch.data.waits_for_build)}
				<p data-testid="waits-for-build">Waits for <a href="/services/{ahead.service.split('/').map(encodeURIComponent).join('/')}/builds">build #{ahead.build} of {ahead.service}</a>, which can be cancelled there.</p>
			{/if}
			{#if watch.data.stages.length === 0}
				<p data-testid="no-stages">{d.status === 'queued' ? 'No stage has started: this deploy is queued and starts when the work ahead of it on this service has finished.' : 'No stage ran.'}</p>
			{:else}
				<ol class="stagegrid" role="list" data-testid="stages">
					{#each watch.data.stages as s, i (s.stage)}
						{const v = $derived(stageView(s, !unfinished))}
						<li data-testid="stage-{s.stage}" data-state={s.state} class={{ skip: v.word === 'Skipped' }} aria-current={unfinished && s.stage === stage ? 'step' : undefined}>
							<span class="small">{i + 1} · {stageLabel(s.stage)}<span class="sr">: </span></span>
							<strong><Mark symbol={v.symbol} icon={v.icon} /> {v.word}</strong>
							{#if s.detail}<span class="small">{s.detail}</span>{/if}
						</li>
					{/each}
				</ol>
			{/if}

			{#if converting}
				<p data-testid="convert-progress">Copying the data into the new version: {converting} so far at the last check. The database is down until the deploy ends; how long that takes is not known.</p>
			{/if}

			{#if pulling && !retrying}
				{const p = $derived(watch.data.progress)}
				{const known = $derived(!!p && p.bytes_total > 0)}
				<div class="pull" data-testid="pull-progress">
					{#if known}
						<label for="pull-bar">Image pull progress</label>
						<progress id="pull-bar" aria-describedby="pull-text" max={p?.bytes_total} value={p?.bytes}></progress>
					{:else}
						<!-- No bar without a size: an animated indeterminate bar cannot be paused (WCAG 2.2.2); the text says it. -->
						<p id="pull-label" class="label">Image pull progress</p>
					{/if}
					<p id="pull-text" data-testid="pull-text">{pullText(p)}</p>
				</div>
			{/if}
		</section>

		{#if unfinished}
			<div class="toolbar" data-vanishes>
				<button type="button" data-testid="cancel-deploy" onclick={cancel} aria-disabled={reason || busy || stale ? 'true' : undefined} aria-describedby={reason || stale ? 'cancel-reason' : undefined}>Cancel deploy</button>
			</div>
			{#if reason || stale}<p id="cancel-reason" class="hint" data-testid="cancel-reason">{stale && !reason ? staleWhy : reason}</p>{/if}
		{:else if !noStart && (d.active || (canRollBackTo(d) && !folder))}
			{#if folder && !noStart && canRollBackTo(d)}<p class="hint">{FOLDER_REASON}</p>{/if}
			{#if stale}<p id="act-stale" class="hint">{staleWhy}</p>{/if}
			{#if locked && (d.active || !isAdmin())}<p id="act-locked" class="hint" data-testid="act-locked">{LOCKED_REFUSAL}</p>{/if}
		{/if}

		{#if watch.data.commands?.length}
			<div class="stack">
				<Card id="cmds" title="Commands" testid="deploy-commands">
					<ul class="rows act" role="list">
						{#each watch.data.commands as r (r.id)}
							{const m = $derived(runMark(r))}
							{const what = $derived(stageLabel(r.kind))}
							<li>
								<span><Mark symbol={m.symbol} icon={m.icon} /> {what}: {m.word}<span class="small">{[r.reason, took(r) && `took ${took(r)}`].filter(Boolean).join(' · ')}</span></span>
								{#if r.has_output}<button type="button" onclick={() => output?.show(ref, r, what.toLowerCase())}>Show output<span class="sr"> of {what.toLowerCase()}</span></button>{/if}
							</li>
						{/each}
					</ul>
				</Card>
			</div>
		{/if}

		<div class="stack">
		<Card id="log" title="Container log ({fullLog ? 'full log' : 'last 40 lines'})" testid="log-section">
			{#if unfinished}
				<p class="note" data-testid="log-message">There is no log while the deploy runs: it is kept when the deploy's container is removed.</p>
			{:else if watch.log.kind === 'none' || watch.log.kind === 'loading'}
				<p class="note">Loading the log…</p>
			{:else if watch.log.kind === 'message'}
				<p class="note" data-testid="log-message">{watch.log.message}</p>
			{:else if watch.log.kind === 'busy' || watch.log.kind === 'error'}
				<p class="note" data-testid="log-message">{watch.log.message}</p>
				<p data-vanishes><button type="button" data-testid="log-retry" onclick={() => void watch.loadLog()}>Try again</button></p>
			{:else if logParts}
				{const out = $derived(fullLog ? logParts.output : tailLines(logParts.output, 40))}
				<p class="hint">Container output is shown as plain text, exactly as the container printed it. It can contain secrets: do not share it.</p>
				{#if watch.log.log.truncated}<p class="note" data-testid="log-truncated">The log file holds more than 1 MiB: only the first 1 MiB is shown.</p>{/if}
				<div class="logbox">
					<a class="skip-log" href="#show-full-log" data-testid="skip-log" onclick={skipLog}>Skip the container log</a>
					{#if fullLog && logParts.header}
						<h3 id="h-loghead">Written by ServerDock</h3>
						<!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrollable log must be reachable by keyboard: plan 0004 accessibility rules) -->
						<pre class="log hdr" tabindex="0" role="group" aria-labelledby="h-loghead" data-testid="log-header">{logParts.header}</pre>
						<h3 id="h-logout">Printed by the container</h3>
					{/if}
					<!-- svelte-ignore a11y_no_noninteractive_tabindex (as above) -->
					<pre class="log" tabindex="0" role="group" aria-labelledby={fullLog && logParts.header ? 'h-logout' : 'log-title'} data-testid={fullLog ? 'log-full' : 'log-tail'}>{out || '(the container printed nothing)'}</pre>
				</div>
				<p>
					<button type="button" id="show-full-log" data-testid="show-full-log" onclick={toggleFull}>{fullLog ? 'Show last 40 lines only' : 'Show full log'}</button>
				</p>
				{#if !fullLog}<p class="hint">The header and stage lines ServerDock wrote are in the full log.</p>{/if}
			{/if}
		</Card>
		</div>
	{/if}

	<div class="actions"><a class="button" href={servicePath({ project, name })}>Back to {ref}</a> <a class="button" href="/services">Back to Services</a></div>
{/if}


<style>
	/* The list of keys takes the card's whole width: beside its label it is a narrow column on a phone. */
	.from-file {
		grid-column: 1 / -1;
	}
	/* The stage grid (plan 0016 step 7): the current stage and a failed one have a 2 px border; a skipped one is
	   dashed and says "Skipped" in words. Forced colours keep every border, so the word and the border carry it. */
	.stagegrid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(9rem, 1fr));
		gap: 0.75rem;
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.stagegrid li {
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		padding: calc(0.75rem + 1px) calc(0.875rem + 1px);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.stagegrid li[aria-current='step'],
	.stagegrid li[data-state='failed'] {
		border: 2px solid var(--text);
		padding: 0.75rem 0.875rem;
	}
	.stagegrid li.skip {
		background: var(--surface-soft);
		border-style: dashed;
	}
	.stagegrid strong {
		display: block;
		margin: 0.125rem 0;
	}
	.pull progress {
		display: block;
		width: min(100%, 24rem);
		height: 1rem;
		margin: 0.25rem 0;
	}
	.pull p {
		margin: 0.5rem 0 0;
		color: var(--muted);
	}
	.pull .label {
		font-weight: 600;
	}
	/* The log: a dark block in every theme (--code-bg), its own focusable scroller; long lines scroll, never wrap. */
	pre.log {
		margin: 0 0 0.75rem;
		padding: 0.875rem 1rem;
		max-height: 20rem;
		overflow: auto;
		white-space: pre;
		font: 0.8125rem/1.65 var(--mono);
		background: var(--code-bg);
		color: var(--code-text);
		border: 1px solid var(--field);
		border-radius: 0.625rem;
	}
	pre.log.hdr {
		border-style: dashed;
		max-height: 12rem;
	}
	h3 {
		margin: 0.75rem 0 0.25rem;
		font-size: 1rem;
	}
	/* A skip link past the log: hidden until it has focus. */
	.logbox {
		position: relative;
	}
	.skip-log {
		position: absolute;
		left: -100vw;
	}
	/* Above the log while it has focus, in the flow, so it never covers a line of the log. */
	.skip-log:focus {
		position: static;
		margin: 0 0 0.5rem;
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		padding: 0 0.75rem;
		background: var(--bg);
		color: var(--text);
		border: 2px solid var(--field);
		border-radius: 0.5rem;
	}
	.mounts {
		margin: 0;
		padding-left: 1.25rem;
	}
	/* D6 / step 12: on a phone the actions stack, full width and 44 px high. */
	@media (max-width: 56.24rem) {
		.toolbar {
			flex-direction: column;
			align-items: stretch;
		}
		.toolbar button {
			width: 100%;
		}
	}
</style>
