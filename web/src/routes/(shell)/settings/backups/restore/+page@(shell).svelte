<script lang="ts">
	// Restore ServerDock from a backup (plan 0054 D3 to D7): choose, try it first, restore, go back. The passphrase stays in this
	// page and is sent twice, for the practice run and for the restore. What the page says of a restore comes from the server's
	// job; while there is no answer it says so, never that nothing happens.
	import { tabGet, tabRemove, tabSet } from '../../../../../lib/tabstore';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, putStateArchive, runAction, setStepUpHandler, withStepUp } from '../../../../../lib/api';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import CommandLines from '../../../../../lib/CommandLines.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../../lib/StepUpDialog.svelte';
	import { sizeText } from '../../../../../lib/maintenance';
	import { ALWAYS, CONSOLE_RESTORE_LINES, GO_BACK_LINES, RESTORE_SENT, RESTORE_STEPS, SENT_BACK, TRY_STEPS, groups, lostSentence, type RestoreSources, type RestoreStatus, type Source } from '../../../../../lib/restore';
	import { docUrl } from '../../../../../lib/site';
	import { absolute } from '../../../../../lib/time';

	/** How long without an answer until the page says ServerDock does not answer. */
	const SILENT_MS = 5 * 60_000;
	/** A request whose answer was lost may still be checking the passphrase: how long before "nothing runs" is believed. */
	const UNSURE_MS = 30_000;

	let status: RestoreStatus | undefined = $state();
	let sources: RestoreSources | undefined = $state();
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	/** The page's one status region: each change is written to it once. */
	let said = $state('');
	let source = $state<Exclude<Source, 'kept'>>('server');
	let pick = $state('');
	let files: FileList | undefined = $state();
	let passphrase = $state('');
	let passError = $state('');
	let busy = $state(false);
	/** The practice run this page started and still shows. */
	let tryId = $state('');
	/** The choice was changed after a practice run: that result is not about it. */
	let stale = $state(false);
	let upload: { sent: number; total: number; cancel: AbortController } | undefined = $state();

	/** The restore that is followed: 0 none, -1 asked for with no answer, else its job. */
	let watch = $state(0);
	let stepSeen = $state('');
	let lost = $state(false);
	let silent = $state(false);
	let signin = $state(false);
	let goneSince = 0;
	let sentAt = 0;
	let removedAny = $state(false);

	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let resultBox: HTMLElement | undefined = $state();
	let stoppedBox: HTMLElement | undefined = $state();
	let signInLink: HTMLAnchorElement | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let followTimer: ReturnType<typeof setTimeout> | undefined;

	let confirm: Dialog | undefined = $state();
	let typed = $state('');
	let code = $state('');
	let openOk = $state(false);
	let dialogError: string | null = $state(null);
	let nameError = $state('');
	let codeError = $state('');
	let remove: Dialog | undefined = $state();
	let removing: RestoreStatus['outside'][number] | undefined = $state();
	let removeName = $state('');
	let removeError: string | null = $state(null);

	const when = (iso: string | null | undefined) => (iso ? absolute(iso) : 'an unknown time');
	const run = $derived(status?.try && status.try.id === tryId ? status.try : undefined);
	const result = $derived(run?.state === 'ok' ? run.comparison : undefined);
	const back = $derived(run?.source === 'kept');
	const copies = $derived(source === 'storage' ? (sources?.storage ?? []) : source === 'server' ? (sources?.server ?? []) : []);
	const chosen = $derived(source === 'upload' ? files?.[0] : copies.find((c) => c.name === pick && !c.elsewhere));
	const stepAt = $derived(RESTORE_STEPS.findIndex((s) => s.id === stepSeen));
	const stepLabel = $derived(RESTORE_STEPS[stepAt]?.label ?? '');
	const restarting = $derived(lost && stepSeen === 'restart');
	const last = $derived(status?.last && (status.last.phase === 'done' || status.last.phase === 'returned') ? status.last : undefined);
	const nothingOutside = $derived(!!status && !status.outside.length && !status.unasked_servers.length);
	/** What the backup of the shown result is, for the line above it. */
	/** A restore that stopped or was cancelled after the last one that got through: its end, not the older result, is the news.
	 *  Ids grow also over a restore, so a later job has a larger one than the journal's. */
	const stopped = $derived.by(() => {
		const j = status?.job;
		if (!j || (j.state !== 'failed' && j.state !== 'cancelled') || j.id <= (status?.last?.job ?? 0)) return '';
		if (j.state === 'cancelled') return 'The restore was cancelled. Nothing was changed.';
		const why = (j.error ?? '').replace(/\s*Nothing was changed\.?$/, '').trim();
		return `The restore stopped. Nothing was changed. ${capital(why) || 'The server does not say why.'} Try the backup again.`;
	});
	const tried = $derived(
		!run ? '' : run.source === 'kept' ? 'how it was before the restore' : `the backup of ${when(run.created)}, ${run.source === 'storage' ? 'from storage' : run.source === 'server' ? 'from this server' : 'from the uploaded file'}`
	);

	const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
	function say(message: string) {
		if (said !== message) said = message;
	}

	async function fail(e: unknown, what: string) {
		if (e instanceof Cancelled) return;
		error = `${what}${e instanceof Error ? capital(e.message) : ''}`;
		await tick();
		alerts?.focus();
	}
	/** Without `outside` the server does not ask Docker: what was listed stays. */
	async function read(outside = false) {
		const before = status;
		const now = await runAction<RestoreStatus>('state.restore_status', { outside });
		status = !outside && before ? { ...now, outside: before.outside, unasked_servers: before.unasked_servers } : now;
	}
	function pickFirst() {
		pick = (source === 'storage' ? sources?.storage : sources?.server)?.find((c) => !c.elsewhere)?.name ?? '';
	}
	/** Another backup was chosen: a result shown is not about it. */
	function changed() {
		stale = stale || !!tryId;
		tryId = '';
		passError = '';
		say('');
	}
	async function load() {
		error = null;
		try {
			sources = await runAction<RestoreSources>('state.restore_sources');
			if (sources.storage_label && sources.storage.some((c) => !c.elsewhere)) source = 'storage';
			pickFirst();
			await read(true);
			// A restore asked for before a reload, or in another tab, is followed here too.
			const j = status?.job;
			if (j && (j.state === 'queued' || j.state === 'running')) await startFollowing(j.id);
		} catch (e) {
			await fail(e, 'The page could not be read: ');
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to read a backup', 'Confirm'));
		void load();
	});
	onDestroy(() => {
		clearTimeout(timer);
		clearTimeout(followTimer);
		upload?.cancel.abort();
		setStepUpHandler(undefined);
	});

	async function follow(): Promise<void> {
		clearTimeout(followTimer);
		try {
			if (lost) {
				const res = await fetch('/healthz', { cache: 'no-store' });
				if (!res.ok) throw new Error('not yet');
			}
			await read();
		} catch (e) {
			if (e instanceof ApiError && e.signedOut) {
				signin = true;
				say('ServerDock is back. Sign in to see the result.');
				await tick();
				signInLink?.focus();
				return;
			}
			goneSince ||= Date.now();
			lost = true;
			silent = Date.now() - goneSince >= SILENT_MS;
			say(silent ? 'ServerDock does not answer. The restore may be running.' : stepSeen === 'restart' ? 'ServerDock is restarting.' : 'No connection to ServerDock. The restore may be running.');
			followTimer = setTimeout(follow, silent ? 5000 : 1000);
			return;
		}
		const wasLost = lost;
		lost = silent = false;
		goneSince = 0;
		const j = status?.job;
		if (j && (j.state === 'queued' || j.state === 'running')) {
			watch = j.id;
			if (wasLost) say('ServerDock answers again. The restore is still running.');
			if (j.step && j.step !== stepSeen) {
				stepSeen = j.step;
				say(RESTORE_STEPS.find((s) => s.id === j.step)?.label ?? '');
			}
			followTimer = setTimeout(follow, 1000);
			return;
		}
		if (watch === -1 && Date.now() - sentAt < UNSURE_MS) {
			followTimer = setTimeout(follow, 1000);
			return;
		}
		// It ended and the session still works: it stopped, was taken back, or never began.
		watch = 0;
		tabRemove(RESTORE_SENT);
		say(j?.state === 'failed' ? 'The restore stopped. Nothing was changed.' : j?.state === 'cancelled' ? 'The restore was cancelled.' : 'No restore is running.');
		await read(true).catch(() => {});
		await tick();
		stoppedBox?.focus();
	}
	async function startFollowing(job: number) {
		watch = job;
		stepSeen = status?.job?.id === job ? (status.job.step ?? '') : '';
		lost = silent = signin = false;
		goneSince = 0;
		if (tabGet(RESTORE_SENT) === null) tabSet(RESTORE_SENT, '');
		say(job === -1 ? 'No answer. The restore may have started.' : 'The restore has started. Keep this page open.');
		await tick();
		document.getElementById('running-title')?.focus();
		await follow();
	}

	async function practised(id: string) {
		if (tryId !== id) return;
		try {
			await read();
		} catch (e) {
			return fail(e, 'The practice run could not be read: ');
		}
		if (tryId !== id) return;
		if (status?.try?.id === id && status.try.state === 'running') timer = setTimeout(() => void practised(id), 1000);
		else {
			say(status?.try?.state === 'ok' ? 'Practice run done.' : 'Practice run failed.');
			await tick();
			resultBox?.focus();
		}
	}
	/** Sends the chosen file and returns the id it is tried by. */
	async function send(file: File): Promise<string> {
		const id = (await withStepUp(() => runAction<{ id: string }>('state.upload_begin', { size: file.size }))).id;
		const cancel = new AbortController();
		upload = { sent: 0, total: file.size, cancel };
		say(`Uploading ${sizeText(file.size)}. Keep this page open.`);
		let half = false;
		try {
			await putStateArchive(id, file, cancel.signal, (sent) => {
				if (upload) upload.sent = sent;
				if (!half && sent * 2 >= file.size && sent < file.size) {
					half = true;
					say('Half of the file is uploaded.');
				}
			});
		} finally {
			// The progress row goes away: the focus in it moves to where the next step starts.
			const inside = !!document.activeElement?.closest('.upload');
			upload = undefined;
			if (inside) void focusTry();
		}
		say('The file is uploaded.');
		return id;
	}
	async function tryIt(kept?: string) {
		if (busy) return;
		error = null;
		links = [];
		passError = '';
		say('');
		if (!kept && !chosen) {
			links = [{ id: source === 'upload' ? 'file' : 'which-title', text: 'Choose a backup' }];
			return fail(new Error('choose a backup first.'), 'Not tried: ');
		}
		if (!kept && !passphrase) {
			passError = 'Type the backup passphrase.';
			links = [{ id: 'pass', text: 'Type the passphrase' }];
			return fail(new Error('the passphrase is missing.'), 'Not tried: ');
		}
		busy = true;
		stale = false;
		tryId = '';
		clearTimeout(timer);
		try {
			let name = kept ?? pick;
			if (!kept && source === 'upload') name = await send(files![0]);
			const input = { source: kept ? 'kept' : source, name, passphrase: kept ? undefined : passphrase };
			tryId = (await withStepUp(() => runAction<{ id: string }>('state.restore_try', input))).id;
			say('Trying the backup.');
			await practised(tryId);
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') {
				say('Upload cancelled.');
				await focusTry();
			} else {
				// Nothing is under way any more: the status must not say it is.
				say('');
				await fail(e, 'Not tried: ');
			}
		} finally {
			busy = false;
		}
	}

	async function focusTry() {
		await tick();
		document.getElementById('try-go')?.focus();
	}

	function ask() {
		typed = code = '';
		openOk = false;
		dialogError = null;
		nameError = codeError = '';
		confirm?.open();
	}
	async function fieldFault(id: string) {
		await tick();
		document.getElementById(id)?.focus();
	}
	async function restore(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !run) return;
		dialogError = null;
		nameError = typed === status?.name ? '' : `Type ${status?.name} exactly.`;
		codeError = /^\d{6}$/.test(code) ? '' : 'Type the 6 digits from your authenticator.';
		if (nameError || codeError) return fieldFault(nameError ? 'r-name' : 'r-code');
		if (result?.opens.length && !openOk) {
			dialogError = 'Tick that you accept which apps open to more people.';
			return fieldFault('r-open');
		}
		busy = true;
		const input = { try: run.id, name: typed, code, passphrase: back ? undefined : passphrase, open_apps: openOk };
		// The signed-out screen says where to look: the session ends with the restore.
		tabSet(RESTORE_SENT, back ? SENT_BACK : run.created ? absolute(run.created) : '');
		sentAt = Date.now();
		try {
			const out = await runAction<{ job: number }>(back ? 'state.restore_back' : 'state.restore', input, undefined, typed);
			busy = false;
			confirm?.close();
			await startFollowing(out.job);
		} catch (err) {
			busy = false;
			if (err instanceof ApiError && err.code === 'network') {
				confirm?.close();
				await startFollowing(-1);
				return;
			}
			tabRemove(RESTORE_SENT);
			const message = err instanceof Error ? capital(err.message) : 'Nothing was changed.';
			code = '';
			if (/passphrase/i.test(message)) dialogError = `${message}. Cancel, correct the passphrase under "2. Which backup", and try again.`;
			else if (/\bcode\b/i.test(message)) codeError = message;
			else if (/typed name/i.test(message)) nameError = message;
			else dialogError = message;
			if (codeError || nameError) await fieldFault(codeError ? 'r-code' : 'r-name');
		}
	}
	const where = (a: RestoreStatus['outside'][number]) => (a.server ? `${a.name} on ${a.server}` : a.name);
	function askRemove(a: RestoreStatus['outside'][number]) {
		removing = a;
		removeName = '';
		removeError = null;
		remove?.open();
	}
	async function removeOutside(e: SubmitEvent) {
		e.preventDefault();
		const a = removing;
		if (!a || busy) return;
		busy = true;
		removeError = null;
		try {
			const out = await withStepUp(() => runAction<{ removed: number; unchecked?: string[] }>('state.outside_remove', { id: a.service, name: removeName }, undefined, removeName));
			removedAny = true;
			await read(true);
			busy = false;
			remove?.close();
			say(`${where(a)} was removed. Its volumes stay.${out.unchecked?.length ? ` Not checked: ${out.unchecked.join(', ')}.` : ''}`);
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (!(err instanceof Cancelled)) removeError = err instanceof Error ? capital(err.message) : 'Nothing was removed.';
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head><title>Restore ServerDock · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/settings">Settings</a> / <a href="/settings/backups">Backups</a></p>
		<PageHeading>Restore ServerDock</PageHeading>
		<p class="sub">Bring back ServerDock’s settings, projects and accounts from a backup.</p>
	</div>
	<div class="actions"><GuideLink href={docUrl('guides/restore-from-s3/')} about="restoring ServerDock" /></div>
</div>
<Alerts {error} {links} status={said} bind:this={alerts} />

{#if watch !== 0}
	<Card id="running" title="Restoring ServerDock" landmark={false} subpage>
		{#if signin}
			<p class="res"><StatusIcon name="info" /> <span>ServerDock is back. Sign in to see the result.</span></p>
			<p><a class="button primary" href="/signed-out?reason=ended" bind:this={signInLink}>Sign in</a></p>
		{:else}
			<ol class="steps">
				{#each RESTORE_STEPS as s, i (s.id)}
					{const at = $derived(i < stepAt ? 'done' : i === stepAt ? 'in progress' : lost && !restarting ? 'unknown' : 'not started')}
					<li aria-current={i === stepAt ? 'step' : undefined}><StatusIcon name={at === 'done' ? 'ok' : at === 'unknown' ? 'warn' : 'info'} /> <span>{s.label}<span class="sr">, {at}</span></span></li>
				{/each}
			</ol>
			<p data-testid="run-note">
				{#if silent}ServerDock does not answer. The restore may be running. The dashboard address may have changed with the backup. On the server, look with: <code>sudo systemctl status serverdock</code>
				{:else if restarting}Waiting for ServerDock to start again. This usually takes under a minute.
				{:else if lost}No connection to ServerDock. {stepLabel ? `Last known step: ${stepLabel}.` : 'No step is known yet.'} The restore may be running.
				{:else if watch === -1}No answer. The restore may have started.
				{:else}Keep this page open.{/if}
			</p>
		{/if}
		<p class="note">If you cannot sign in afterwards, go back on the server:</p>
		<CommandLines lines={GO_BACK_LINES} />
	</Card>
{:else if status}
	{#if stopped}
		<div class="res" tabindex="-1" bind:this={stoppedBox}><StatusIcon name="error" /> <span>{stopped}</span></div>
	{/if}
	{#if !status.supervised}
		<Card id="console" title="Restore on the server’s console" landmark={false}>
			<p>Nothing would start ServerDock again here, so this page can only try a backup. To restore, run on the server:</p>
			<CommandLines lines={CONSOLE_RESTORE_LINES} />
		</Card>
	{/if}

	{#if last}
		<Card id="last" title={stopped ? 'An earlier restore' : last.phase === 'returned' ? 'The restore did not finish' : last.kind === 'back' ? 'Back to before the restore' : 'Restored'} landmark={false}>
			{#if last.phase === 'returned'}
				<p class="res"><StatusIcon name="warn" /> <span>ServerDock is as it was before. {capital(last.error ?? '')}. Try the backup again, or choose another one.</span></p>
			{:else}
				<p class="res"><StatusIcon name="ok" /> <span>{last.kind === 'back' ? 'ServerDock is as it was before the restore.' : `ServerDock is as it was in the backup of ${when(last.backup_time)}.`}</span></p>
			{/if}
			{#if last.phase === 'done' && nothingOutside && !removedAny}<p>No app runs outside ServerDock. Look at <a href="/projects">your apps</a>: some may have to be started or deployed again.</p>{/if}
			{#if status.back}
				<p class="note">How it was before is kept until {absolute(status.back.until)}.</p>
				<button type="button" onclick={() => tryIt(status!.back!.name)} aria-disabled={busy ? 'true' : undefined}>Try going back (changes nothing)</button>
			{/if}
		</Card>
	{/if}

	{#if !nothingOutside || removedAny}
		<Card id="outside" title="Check your apps" landmark={false}>
			<p class="note">These containers keep running outside what the restored ServerDock knows. Nothing is removed until you decide.</p>
			{#if nothingOutside}<p>Nothing runs outside ServerDock any more.</p>{/if}
			<ul class="rows" role="list">
				{#each status.outside as a (`${a.server ?? ''}/${a.service}`)}
					<li>
						<span><b>{a.name}</b>{#if a.server}{' '}on {a.server}{/if}<br />{a.known ? 'Deployed after the backup: not reachable until you deploy it again.' : 'Added after the backup.'}</span>
						{#if a.known}
							<a class="button" href="/services/{a.name}">Open to deploy again<span class="sr"> {a.name}</span></a>
						{:else}
							<button type="button" onclick={() => askRemove(a)}>Remove…<span class="sr"> {where(a)}</span></button>
						{/if}
					</li>
				{/each}
			</ul>
			{#if status.unasked_servers.length}<p><StatusIcon name="warn" /> Not checked, the server did not answer: {status.unasked_servers.join(', ')}.</p>{/if}
		</Card>
	{/if}

	<div class="duo">
		<Card id="from" title="1. Where is the backup" landmark={false}>
			<fieldset class="plain">
				<legend class="sr">Where is the backup</legend>
				<label class="pickrow"><input type="radio" bind:group={source} value="storage" onchange={() => { pickFirst(); changed(); }} disabled={!sources?.storage_label} /><span><b>Storage</b><span class="small">{sources?.storage_label || sources?.storage_error || 'No storage target is set'}</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="server" onchange={() => { pickFirst(); changed(); }} /><span><b>This server</b><span class="small">{sources?.server_dir}</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="upload" onchange={changed} /><span><b>Upload a file</b><span class="small">A backup file you downloaded earlier, at most 512 MiB</span></span></label>
			</fieldset>
		</Card>

		<Card id="which" title="2. Which backup" landmark={false}>
			{#if source === 'upload'}
				<div class="field">
					<label for="file">Backup file</label>
					<input id="file" type="file" bind:files onchange={changed} aria-describedby="file-note" />
					<p class="note" id="file-note">Restore only a backup that you made. Whoever made it decides who can sign in.</p>
				</div>
			{:else if copies.length === 0}
				<p class="note">There is no backup here.</p>
			{:else}
				<fieldset class="plain list">
					<legend class="sr">Which backup</legend>
					{#each copies as c (c.name)}
						<label class="pickrow"><input type="radio" bind:group={pick} value={c.name} disabled={c.elsewhere} onchange={changed} /><span><b>{absolute(c.at)}</b><span class="small">{sizeText(c.size)}{c.elsewhere ? ', in a storage that is no longer chosen' : ''}</span></span></label>
					{/each}
				</fieldset>
			{/if}
			<Field id="pass" label="Backup passphrase" type="password" bind:value={passphrase} autocomplete="off" error={passError} />
		</Card>
	</div>

	<Card id="try" title="3. Try it first" landmark={false}>
		<div class="textrow">
			<p class="note">A practice run shows what would change and changes nothing.</p>
			<button type="button" id="try-go" class={result ? '' : 'primary'} onclick={() => tryIt()} aria-disabled={busy || run?.state === 'running' ? 'true' : undefined}>Try it first</button>
		</div>
		{#if upload}
			<div class="upload">
				<progress max={upload.total} value={upload.sent} aria-label="Upload"></progress>
				<span>{sizeText(upload.sent)} of {sizeText(upload.total)}</span>
				<button type="button" onclick={() => upload?.cancel.abort()}>Cancel upload</button>
			</div>
			<p class="note">Keep this page open.</p>
		{/if}
		{#if run?.state === 'running'}
			<p><StatusIcon name="info" /> {TRY_STEPS[(run.step as keyof typeof TRY_STEPS) || 'check']}…</p>
		{/if}
		{#if stale && !run}<p><StatusIcon name="info" /> Try this backup first: the result shown before was about another one.</p>{/if}
		{#if run && run.state !== 'running'}
			<div class="result" tabindex="-1" bind:this={resultBox}>
				{#if back}<h3 class="going">Going back</h3>{/if}
				{#if run.state === 'failed'}
					<p class="res"><StatusIcon name="error" /> <span>{run.error} Choose another backup, or check the passphrase.</span></p>
				{:else if result}
					<p class="res"><StatusIcon name="ok" /> <span>{back ? 'ServerDock can go back to before the restore.' : `The backup of ${when(run.created)} can be restored.`}</span></p>
					<p class="note">This result is about {tried}.</p>
					{#if result.other_install}<p><StatusIcon name="warn" /> This backup is from another installation. The apps of this one keep running, but ServerDock no longer sees them.</p>{/if}
					<div class="three">
						{#each groups(result) as g (g.title)}
							<section>
								<h3>{#if g.warn}<StatusIcon name="warn" />{/if} {g.title}</h3>
								<ul>{#each g.items as it (it)}<li>{it}</li>{/each}</ul>
								{#if g.note}<p class="small">{g.note}</p>{/if}
							</section>
						{/each}
						<section>
							<h3>After every restore</h3>
							<ul>
								<li>{lostSentence(back, run.created)}</li>
								{#each ALWAYS as a (a)}<li>{a}</li>{/each}
							</ul>
						</section>
					</div>
					{#if status.supervised}
						<button type="button" class="primary" onclick={ask}>{back ? 'Go back to before the restore…' : 'Restore…'}</button>
					{/if}
				{/if}
			</div>
		{/if}
	</Card>
{:else if !error}
	<p class="note">Loading…</p>
{:else}
	<button type="button" onclick={load}>Try again</button>
{/if}

<StepUpDialog bind:this={stepUp} />

<Dialog bind:this={confirm} title={back ? 'Go back to before the restore?' : 'Restore ServerDock?'} dismissable={!busy} onclose={() => (code = '')}>
	<p><strong>{lostSentence(back, run?.created)}</strong></p>
	<p>{back ? 'To undo this later, use the server commands below.' : 'For 7 days you can go back from this page.'}</p>
	<p>{back ? 'ServerDock returns to how it was before the restore.' : `ServerDock goes back to the backup of ${when(run?.created)}.`} The dashboard is away for usually under a minute, and everyone signs in again. Containers keep running and their data is not changed.</p>
	{#if result}
		{#each groups(result).filter((g) => g.warn) as g (g.title)}
			<p><StatusIcon name="warn" /> {g.title}: {g.items.join('; ')}</p>
		{/each}
	{/if}
	<p>If you cannot sign in afterwards, go back on the server:</p>
	<CommandLines lines={GO_BACK_LINES} />
	{#if dialogError}<p role="alert" class="res"><StatusIcon name="error" /> <span>{dialogError}</span></p>{/if}
	<form novalidate onsubmit={restore} aria-busy={busy}>
		<Field id="r-name" label="Type {status?.name ?? ''} to confirm" bind:value={typed} autocomplete="off" error={nameError} />
		<Field id="r-code" label="Code from your authenticator" bind:value={code} inputmode="numeric" autocomplete="one-time-code" maxlength={6} error={codeError} />
		{#if result?.opens.length}
			<label class="check"><input id="r-open" type="checkbox" bind:checked={openOk} /> <span>I accept that these apps open to more people: {result.opens.map((o) => o.name).join(', ')}</span></label>
		{/if}
		<p role="status">{busy ? 'Checking the passphrase and code…' : ''}</p>
		<div class="actions">
			<button type="submit" class="danger-confirm" aria-disabled={busy ? 'true' : undefined}>{back ? 'Go back' : 'Restore ServerDock'}</button>
			<button type="button" onclick={() => !busy && confirm?.close()} aria-disabled={busy ? 'true' : undefined}>Cancel</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={remove} title="Remove {removing ? where(removing) : ''}?" dismissable={!busy}>
	<p>Its containers are stopped and removed. Its volumes, and so its data, stay on the server.</p>
	{#if removeError}<p role="alert" class="res"><StatusIcon name="error" /> <span>{removeError}</span></p>{/if}
	<form novalidate onsubmit={removeOutside} aria-busy={busy}>
		<Field id="o-name" label="Type {removing?.name ?? ''} to confirm{removing?.server ? ` (on ${removing.server})` : ''}" bind:value={removeName} autocomplete="off" />
		<p role="status">{busy ? 'Removing…' : ''}</p>
		<div class="actions">
			<button type="submit" class="danger-confirm" aria-disabled={busy ? 'true' : undefined}>Remove</button>
			<button type="button" onclick={() => !busy && remove?.close()} aria-disabled={busy ? 'true' : undefined}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	.plain {
		margin: 0;
		padding: 0;
		border: 0;
		background: none;
	}
	.list {
		max-height: 20rem;
		overflow: auto;
		margin-bottom: 1rem;
	}
	.pickrow {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		min-height: var(--target);
		padding: 0.625rem 0.75rem;
		margin: 0 0 0.5rem;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		cursor: pointer;
	}
	.pickrow:has(:checked) {
		border-color: var(--text);
		background: var(--surface-soft);
	}
	.pickrow input {
		flex: none;
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
	.pickrow > span {
		display: grid;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.result {
		margin-top: 1rem;
		padding-top: 1rem;
		border-top: 1px solid var(--line);
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 0.875rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.three {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 16rem), 1fr));
		gap: 0.75rem;
		margin: 0 0 1rem;
	}
	.three section {
		min-width: 0;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		overflow-wrap: anywhere;
	}
	h3 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
		font-size: 0.875rem;
	}
	ul {
		margin: 0;
		padding-left: 1.125rem;
	}
	.rows,
	.steps {
		list-style: none;
		padding: 0;
	}
	.rows li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.steps li {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
	}
	.steps [aria-current] {
		font-weight: 600;
	}
	.check {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		margin-bottom: 0.75rem;
		overflow-wrap: anywhere;
	}
	.check input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
	}
	code {
		overflow-wrap: anywhere;
	}
	.upload {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.75rem;
		margin-top: 0.75rem;
	}
	.upload progress {
		flex: 1 1 12rem;
		min-width: 0;
	}
	.going {
		margin-bottom: 0.75rem;
	}
</style>
