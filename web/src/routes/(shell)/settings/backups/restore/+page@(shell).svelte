<script lang="ts">
	// Restore ServerDock from a backup (plan 0054 D3 to D7): choose, try it first, restore, go back. The passphrase stays in this
	// page and is sent twice, for the practice run and for the restore.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, putStateArchive, runAction, setStepUpHandler, withStepUp } from '../../../../../lib/api';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import StepUpDialog from '../../../../../lib/StepUpDialog.svelte';
	import { sizeText } from '../../../../../lib/maintenance';
	import { ALWAYS, CONSOLE_BACK, CONSOLE_RESTORE, RESTORE_STEPS, TRY_STEPS, groups, type RestoreSources, type RestoreStatus, type Source } from '../../../../../lib/restore';
	import { docUrl } from '../../../../../lib/site';
	import { absolute } from '../../../../../lib/time';

	let status: RestoreStatus | undefined = $state();
	let sources: RestoreSources | undefined = $state();
	let error: string | null = $state(null);
	let said = $state('');
	let source = $state<Exclude<Source, 'kept'>>('server');
	let pick = $state('');
	let files: FileList | undefined = $state();
	let passphrase = $state('');
	let busy = $state(false);
	/** The practice run this page started; another one of the session (another tab) is not shown as its own. */
	let tryId = $state('');
	/** The restore job this page started. */
	let job = $state(0);
	let away = $state<'' | 'restarting' | 'silent' | 'signin'>('');
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let resultBox: HTMLElement | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let goneSince = 0;

	let confirm: Dialog | undefined = $state();
	let typed = $state('');
	let code = $state('');
	let openOk = $state(false);
	let dialogError: string | null = $state(null);
	let remove: Dialog | undefined = $state();
	let removing: RestoreStatus['outside'][number] | undefined = $state();
	let removeName = $state('');
	let removeError: string | null = $state(null);

	const run = $derived(status?.try && status.try.id === tryId ? status.try : undefined);
	const result = $derived(run?.state === 'ok' ? run.comparison : undefined);
	const back = $derived(run?.source === 'kept');
	const copies = $derived(source === 'storage' ? (sources?.storage ?? []) : source === 'server' ? (sources?.server ?? []) : []);
	const chosen = $derived(source === 'upload' ? files?.[0] : copies.find((c) => c.name === pick && !c.elsewhere));
	const working = $derived(job > 0 && (status?.job?.id !== job || status.job.state === 'queued' || status.job.state === 'running'));
	const stepAt = $derived(Math.max(0, RESTORE_STEPS.findIndex((s) => s.id === status?.job?.step)));
	const last = $derived(status?.last && (status.last.phase === 'done' || status.last.phase === 'returned') ? status.last : undefined);

	async function fail(e: unknown, what: string) {
		if (e instanceof Cancelled) return;
		error = `${what}${e instanceof Error ? e.message : ''}`;
		await tick();
		alerts?.focus();
	}
	async function read(outside = false) {
		status = await runAction<RestoreStatus>('state.restore_status', { outside });
	}
	function pickFirst() {
		pick = (source === 'storage' ? sources?.storage : sources?.server)?.find((c) => !c.elsewhere)?.name ?? '';
	}
	async function load() {
		error = null;
		try {
			sources = await runAction<RestoreSources>('state.restore_sources');
			if (sources.storage_label && sources.storage.some((c) => !c.elsewhere)) source = 'storage';
			pickFirst();
			await read(true);
		} catch (e) {
			await fail(e, 'The page could not be read: ');
		}
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to read a backup', 'Confirm'));
		sessionStorage.removeItem('sd-restore');
		void load();
	});
	onDestroy(() => {
		clearTimeout(timer);
		setStepUpHandler(undefined);
	});

	async function tried() {
		try {
			await read();
		} catch (e) {
			return fail(e, 'The practice run could not be read: ');
		}
		if (status?.try?.id === tryId && status.try.state === 'running') timer = setTimeout(tried, 1000);
		else {
			await tick();
			resultBox?.focus();
		}
	}
	async function tryIt(kept?: string) {
		if (busy) return;
		error = null;
		if (!kept && (!chosen || !passphrase)) return fail(new Error(!chosen ? 'choose a backup first.' : 'type the backup passphrase.'), 'Not tried: ');
		busy = true;
		clearTimeout(timer);
		try {
			let name = kept ?? pick;
			if (!kept && source === 'upload') {
				const file = files![0];
				said = 'Uploading the file.';
				name = (await withStepUp(() => runAction<{ id: string }>('state.upload_begin', { size: file.size }))).id;
				await putStateArchive(name, file);
			}
			const input = { source: kept ? 'kept' : source, name, passphrase: kept ? undefined : passphrase };
			tryId = (await withStepUp(() => runAction<{ id: string }>('state.restore_try', input))).id;
			said = 'Trying the backup.';
			await tried();
		} catch (e) {
			await fail(e, 'Not tried: ');
		} finally {
			busy = false;
		}
	}

	function ask() {
		typed = code = '';
		openOk = false;
		dialogError = null;
		confirm?.open();
	}
	/** One look a second while the restore runs; once the server is gone, /healthz until it answers again. */
	async function follow() {
		try {
			if (away) {
				const res = await fetch('/healthz', { cache: 'no-store' });
				if (!res.ok) throw new Error('not yet');
			}
			await read();
			if (away) {
				// The session still works: it was taken back, or it never restarted.
				away = '';
				job = 0;
				said = 'ServerDock answers again.';
				return;
			}
		} catch (e) {
			if (e instanceof ApiError && e.signedOut) {
				away = 'signin';
				return;
			}
			goneSince ||= Date.now();
			away = Date.now() - goneSince > 5 * 60_000 ? 'silent' : 'restarting';
		}
		if (working || away) timer = setTimeout(follow, 1000);
	}
	async function restore(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !run) return;
		busy = true;
		dialogError = null;
		try {
			const input = { try: run.id, name: typed, code, passphrase: back ? undefined : passphrase, open_apps: openOk };
			// The signed-out screen says where to look: the session ends with the restore.
			sessionStorage.setItem('sd-restore', '1');
			const out = await runAction<{ job: number }>(back ? 'state.restore_back' : 'state.restore', input, undefined, typed);
			confirm?.close();
			job = out.job;
			goneSince = 0;
			await follow();
		} catch (err) {
			sessionStorage.removeItem('sd-restore');
			dialogError = err instanceof Error ? err.message : 'Nothing was changed.';
			code = '';
		} finally {
			busy = false;
		}
	}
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
			remove?.close();
			said = `${a.name} was removed. Its volumes stay.${out.unchecked?.length ? ` Not checked: ${out.unchecked.join(', ')}.` : ''}`;
			await read(true);
		} catch (err) {
			if (!(err instanceof Cancelled)) removeError = err instanceof Error ? err.message : 'Nothing was removed.';
		} finally {
			busy = false;
		}
	}
	const when = (iso: string | null | undefined) => (iso ? absolute(iso) : 'an unknown time');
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
<Alerts {error} status={said} bind:this={alerts} />

{#if job > 0 && (working || away)}
	<Card id="running" title="Restoring ServerDock" landmark={false}>
		{#if away === 'signin'}
			<p class="res"><StatusIcon name="info" /> <span>ServerDock is back. Sign in to see the result.</span></p>
			<a class="button primary" href="/login">Sign in</a>
		{:else}
			<ol class="steps">
				{#each RESTORE_STEPS as s, i (s.id)}
					{const done = $derived(!!away || i < stepAt)}
					<li aria-current={!away && i === stepAt ? 'step' : undefined}><StatusIcon name={done ? 'ok' : 'info'} /> {s.label}</li>
				{/each}
			</ol>
			<p role="status">{away === 'silent' ? 'ServerDock does not answer yet. On the server, look with: sudo systemctl status serverdock' : away ? 'Waiting for ServerDock to start again. This usually takes under a minute.' : 'Keep this page open.'}</p>
		{/if}
		<p class="note">If you cannot sign in afterwards, run this on the server to go back: <code>{CONSOLE_BACK}</code></p>
	</Card>
{:else if status}
	{#if status.job?.id === job && status.job.state === 'failed'}
		<p class="res" role="alert"><StatusIcon name="error" /> <span>The restore did not start: {status.job.error}</span></p>
	{/if}
	{#if !status.supervised}
		<Card id="console" title="Restore on the server’s console" landmark={false}>
			<p>Nothing would start ServerDock again here, so this page can only try a backup. To restore, stop ServerDock and run:</p>
			<p><code>{CONSOLE_RESTORE}</code></p>
		</Card>
	{/if}

	{#if last}
		<Card id="last" title={last.phase === 'returned' ? 'The restore did not finish' : last.kind === 'back' ? 'Back to before the restore' : 'Restored'} landmark={false}>
			{#if last.phase === 'returned'}
				<p class="res"><StatusIcon name="warn" /> <span>ServerDock is as it was before. {last.error}</span></p>
			{:else}
				<p class="res"><StatusIcon name="ok" /> <span>{last.kind === 'back' ? 'ServerDock is as it was before the restore.' : `ServerDock is as it was in the backup of ${when(last.backup_time)}.`}</span></p>
			{/if}
			{#if status.back}
				<p class="note">How it was before is kept until {absolute(status.back.until)}.</p>
				<button type="button" onclick={() => tryIt(status!.back!.name)} aria-disabled={busy ? 'true' : undefined}>Check going back</button>
			{/if}
		</Card>
	{/if}

	{#if status.outside.length || status.unasked_servers.length}
		<Card id="outside" title="Check your apps" landmark={false}>
			<p class="note">These containers keep running outside what the restored ServerDock knows. Nothing is removed until you decide.</p>
			<ul class="rows" role="list">
				{#each status.outside as a (`${a.server ?? ''}/${a.service}`)}
					<li>
						<span><b>{a.name}</b>{#if a.server}{' '}on {a.server}{/if}<br />{a.known ? 'Deployed after the backup: not reachable until you deploy it again.' : 'Added after the backup.'}</span>
						{#if a.known}
							<a class="button" href="/services/{a.name}">Open to deploy again<span class="sr"> {a.name}</span></a>
						{:else}
							<button type="button" onclick={() => askRemove(a)}>Remove…<span class="sr"> {a.name}</span></button>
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
				<label class="pickrow"><input type="radio" bind:group={source} value="storage" onchange={pickFirst} disabled={!sources?.storage_label} /><span><b>Storage</b><span class="small">{sources?.storage_label || sources?.storage_error || 'No storage target is set'}</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="server" onchange={pickFirst} /><span><b>This server</b><span class="small">{sources?.server_dir}</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="upload" /><span><b>Upload a file</b><span class="small">A backup file you downloaded earlier, at most 512 MiB</span></span></label>
			</fieldset>
		</Card>

		<Card id="which" title="2. Which backup" landmark={false}>
			{#if source === 'upload'}
				<div class="field">
					<label for="file">Backup file</label>
					<input id="file" type="file" bind:files />
				</div>
			{:else if copies.length === 0}
				<p class="note">There is no backup here.</p>
			{:else}
				<fieldset class="plain list">
					<legend class="sr">Which backup</legend>
					{#each copies as c (c.name)}
						<label class="pickrow"><input type="radio" bind:group={pick} value={c.name} disabled={c.elsewhere} /><span><b>{absolute(c.at)}</b><span class="small">{sizeText(c.size)}{c.elsewhere ? ', in a storage that is no longer chosen' : ''}</span></span></label>
					{/each}
				</fieldset>
			{/if}
			<Field id="pass" label="Backup passphrase" type="password" bind:value={passphrase} autocomplete="off" />
		</Card>
	</div>

	<Card id="try" title="3. Try it first" landmark={false}>
		<div class="textrow">
			<p class="note">A practice run shows what would change and changes nothing.</p>
			<button type="button" class={result ? '' : 'primary'} onclick={() => tryIt()} aria-disabled={busy || run?.state === 'running' ? 'true' : undefined}>Try it first</button>
		</div>
		{#if run?.state === 'running'}
			<p><StatusIcon name="info" /> {TRY_STEPS[(run.step as keyof typeof TRY_STEPS) || 'check']}…</p>
		{/if}
		{#if run && run.state !== 'running'}
			<div class="result" tabindex="-1" bind:this={resultBox}>
				{#if run.state === 'failed'}
					<p class="res"><StatusIcon name="error" /> <span>{run.error}</span></p>
				{:else if result}
					<p class="res"><StatusIcon name="ok" /> <span>{back ? 'ServerDock can go back to before the restore.' : `The backup of ${when(run.created)} can be restored.`}</span></p>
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
							<ul>{#each ALWAYS as a (a)}<li>{a}</li>{/each}</ul>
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

<Dialog bind:this={confirm} title={back ? 'Go back to before the restore?' : 'Restore ServerDock?'} onclose={() => (code = '')}>
	<p>{back ? 'ServerDock returns to how it was before the restore. What was changed since is lost.' : `ServerDock goes back to the backup of ${when(run?.created)}.`} The dashboard is away for usually under a minute, and everyone signs in again.</p>
	<p>Containers keep running and their data is not changed. Apps deployed after the backup are not reachable until you deploy them again.</p>
	<p>If you cannot sign in afterwards, run on the server: <code>{CONSOLE_BACK}</code></p>
	{#if dialogError}<p role="alert" class="res"><StatusIcon name="error" /> <span>{dialogError}</span></p>{/if}
	<form novalidate onsubmit={restore} aria-busy={busy}>
		<Field id="r-name" label="Type {status?.name ?? ''} to confirm" bind:value={typed} autocomplete="off" />
		<Field id="r-code" label="Code from your authenticator" bind:value={code} inputmode="numeric" autocomplete="one-time-code" maxlength={6} />
		{#if result?.opens.length}
			<label class="check"><input type="checkbox" bind:checked={openOk} /> <span>I accept that these apps open to more people: {result.opens.map((o) => o.name).join(', ')}</span></label>
		{/if}
		<div class="actions">
			<button type="submit" class="danger-confirm" aria-disabled={busy ? 'true' : undefined}>{back ? 'Go back' : 'Restore ServerDock'}</button>
			<button type="button" onclick={() => confirm?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={remove} title="Remove {removing?.name ?? ''}?">
	<p>Its containers are stopped and removed. Its volumes, and so its data, stay on the server.</p>
	{#if removeError}<p role="alert" class="res"><StatusIcon name="error" /> <span>{removeError}</span></p>{/if}
	<form novalidate onsubmit={removeOutside} aria-busy={busy}>
		<Field id="o-name" label="Type {removing?.name ?? ''} to confirm" bind:value={removeName} autocomplete="off" />
		<div class="actions">
			<button type="submit" class="danger-confirm" aria-disabled={busy ? 'true' : undefined}>Remove</button>
			<button type="button" onclick={() => remove?.close()}>Cancel</button>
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
</style>
