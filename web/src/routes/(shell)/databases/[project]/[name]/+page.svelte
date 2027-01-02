<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	import RefreshButton from '../../../../../lib/RefreshButton.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	// One database (plan 0008): how to connect, the backup schedule, the backups and restores. A restore is
	// destructive: it needs the typed <project>/<service>, and a verified backup is
	// taken first. States are a glyph and a word; a size that was not recorded says unknown.
	import { isAdmin } from '../../../../../lib/me.svelte';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, giveUpAfter, runAction, unknownOutcome } from '../../../../../lib/api';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import { screen } from '../../../../../lib/screen.svelte';
	import EnvironmentSwitcher from '../../../../../lib/EnvironmentSwitcher.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import FormDialog from '../../../../../lib/FormDialog.svelte';
	import LoadDialog, { type App } from '../../../../../lib/LoadDialog.svelte';
	import LoadStatus from '../../../../../lib/LoadStatus.svelte';
	import { lastLoad, loadLine, type Load, type Stopped } from '../../../../../lib/loads';
	import ConfirmDialog from '../../../../../lib/ConfirmDialog.svelte';
	import GuideLink from '../../../../../lib/GuideLink.svelte';
	import { focusStatus } from '../../../../../lib/focus';
	import TargetSelect from '../../../../../lib/TargetSelect.svelte';
	import { leftWords, type Target, type Targets, type TargetUse } from '../../../../../lib/targets';
	import DatabaseUpgrade from '../../../../../lib/DatabaseUpgrade.svelte';
	import DatabaseAccess from '../../../../../lib/DatabaseAccess.svelte';
	import PoolerCard from '../../../../../lib/PoolerCard.svelte';
	import DatabaseHead from '../../../../../lib/DatabaseHead.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import { upgradeNews } from '../../../../../lib/upgrades';
	import { previewNumber } from '../../../../../lib/previews';
	import { PRESETS, backupState, engineLabel, kindWord, listDatabases, presetOf, scheduleWords, size, testWords, LOCKED_BACKUP_URL, LOCK_WAIT, type Backup, type BackupList, type Database, type Queued, type ScheduleOutput } from '../../../../../lib/databases';
	import { DATABASE_OPEN, DATABASE_UNCHECKED, listServices, loadErrorMessage } from '../../../../../lib/services';
	import { absolute } from '../../../../../lib/time';
	import { takeDbCreated } from '../../../../../lib/flow.svelte';

	// A member reads the backups; the schedule and the buttons are an administrator's.
	const may = isAdmin();
	let preview = $state(false);
	let environment = $state('');
	let serviceState: string | undefined = $state();
	const ref = $derived(`${page.params.project ?? ''}/${page.params.name ?? ''}`);
	let db: Database | undefined = $state();
	let open = $state(false);
	let unchecked = $state(false);
	let list: BackupList | undefined = $state();
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let targets: Target[] = $state([]);
	let targetChoice = $state('0');
	let pooler: PoolerCard | undefined = $state();
	/** The newest "Load a dump" of this database (plan 0057). */
	let loaded: Load | undefined = $state();
	let loader: LoadDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let starting = $state(false);
	// What was read of one database is not shown on another.
	$effect.pre(() => {
		void ref;
		loaded = undefined;
	});
	const loadable = $derived(!!db && !db.on_another_server && !preview && ['postgres', 'mysql', 'redis', 'mongodb'].includes(db.engine));
	const incomplete = $derived(loaded?.state === 'incomplete' && !loaded.put_back);
	const stillStopped = $derived(incomplete ? ((loaded?.stopped ?? []) as Stopped[]) : []);
	const before = $derived(list?.backups.find((b) => b.id === loaded?.pre_backup && b.state === 'verified'));

	/** The apps of the project a load stops: those whose variables point at this database are ticked. */
	async function appsOfProject(): Promise<App[]> {
		const [project, name] = [page.params.project ?? '', page.params.name ?? ''];
		const [services, dbs, links] = await Promise.all([
			listServices(),
			listDatabases(),
			runAction<{ links: { from: string; to: string }[]; unread: string[] }>('projects.links', { project })
		]);
		return services
			.filter((s) => s.service.startsWith(`${project}/`) && !dbs.some((d) => d.service === s.service))
			.map((s) => {
				const app = s.service.slice(project.length + 1);
				return { service: s.service, uses: links.links.some((l) => l.from === app && l.to === name), unknown: links.unread.includes(app) };
			});
	}

	async function startAgain() {
		if (starting) return;
		const apps = stillStopped.map((s) => s.ref);
		const ok = await confirm?.ask({
			title: `Start ${apps.join(', ')} on the incomplete database ${ref}?`,
			lines: ['They can write into half a database.'],
			confirm: 'Start them',
			danger: true
		});
		if (!ok || starting) return;
		starting = true;
		status = 'Starting the apps...';
		alert = null;
		links = [];
		const started: string[] = [];
		const failed: string[] = [];
		for (const app of apps) {
			try {
				await runAction('services.start', { service: app });
				started.push(app);
			} catch (err) {
				failed.push(`${app} (${err instanceof ApiError ? err.message : 'no answer'})`);
			}
		}
		await load();
		starting = false;
		if (failed.length) await showAlert(`Not started: ${failed.join(', ')}.${started.length ? ` Start queued for ${started.join(', ')}.` : ''}`);
		else status = `Start queued for ${started.join(', ')}. An app is running once its health check passes.`;
	}
	let access: DatabaseAccess | undefined = $state();
	/** A target was saved and could not be read back: the one shown before is not the truth. */
	let targetStale = $state(false);
	let ctrl: AbortController | undefined;

	let cron = $state('');
	let choice = $state('off');
	let links: { id: string; text: string }[] = $state([]);
	let tz = $state('UTC');
	let keep = $state('7');
	let testDays = $state('0');
	let loadedAt = $state(0);
	let schedErrors: Record<string, string> = $state({});
	let busy = $state(false);
	// What the two forms held when they were last filled or saved: a reload fills them again only
	// while nobody has changed them since.
	const scheduleForm = () => JSON.stringify([cron, choice, tz, keep, testDays]);
	let scheduleFilled: string | undefined;
	let targetFilled: string | undefined;

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const [all, l, services] = await Promise.all([listDatabases(c.signal), runAction<BackupList>('backups.list', { service: ref }, c.signal), listServices(c.signal).catch(() => undefined)]);
			if (c !== ctrl) return;
			// only the services list says whether it lets a wrong password in; unread keeps what was said
			const own = services?.find((s) => s.service === ref);
			if (services) [open, unchecked] = [!!own?.database_open, !!own?.database_unchecked];
			if (own) preview = previewNumber(own.environment) > 0;
			if (own) environment = own.environment ?? '';
			if (own) serviceState = own.state;
			const before = db?.upgrade;
			db = all.find((d) => d.service === ref);
			list = l;
			targetStale = false;
			loadError = null;
			loadedAt = Date.now();
			if (!busy) {
				if (targetFilled === undefined || targetChoice === targetFilled) targetFilled = targetChoice = String(l.target_chosen ? l.target_id : 0);
				if (scheduleFilled === undefined || scheduleForm() === scheduleFilled) {
					cron = l.schedule ?? '';
					choice = presetOf(cron);
					tz = l.timezone || 'UTC';
					keep = String(l.keep);
					testDays = String(l.restore_test_days ?? 0);
					scheduleFilled = scheduleForm();
				}
			}
			// an unread load keeps what was shown
			if (may) {
				const now = await lastLoad(ref, undefined, c.signal).catch(() => loaded);
				if (c !== ctrl) return;
				loaded = now;
			}
			// only an administrator may read them; without them the choice is simply not offered
			if (may) targets = await runAction<Targets>('backups.targets', {}, c.signal).then((t) => t.targets, () => []);
			if (c !== ctrl) return;
			if (announce) status = `Updated. ${upgradeNews(before, db)}${loaded ? `${loadLine(loaded)} ` : ''}${l.backups.length} ${l.backups.length === 1 ? 'backup' : 'backups'}. ${testWords(l.restore_test, loadedAt)}`;
			return true;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		const made = takeDbCreated(ref);
		if (made) status = `${ref} created. ${made}`;
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
	});

	/** A card's refused or failed action: said and focused. */
	async function showAlert(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		alert = msg;
		links = l;
		await tick();
		alerts?.focus();
	}

	async function saveSchedule(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		const k = Number(keep);
		if (!/^\d+$/.test(keep.trim()) || k < 1 || k > 90) errs.keep = 'A whole number from 1 to 90.';
		const days = Number(testDays);
		if (!/^\d+$/.test(testDays.trim()) || days > 90) errs.test = 'A whole number from 0 (off) to 90.';
		const want = choice === 'custom' ? cron.trim() : (PRESETS.find((p) => p.id === choice)?.cron ?? '');
		if (choice === 'custom' && cron.trim() !== '' && cron.trim().split(/\s+/).length !== 5 && !cron.trim().startsWith('@')) errs.cron = 'Five fields: minute hour day-of-month month day-of-week, for example 30 3 * * * (03:30 every day).';
		schedErrors = errs;
		if (Object.keys(errs).length) {
			alert = 'The schedule was not saved. Check the fields marked below.';
			links = Object.keys(errs).map((k) => ({ id: `sch-${k}`, text: `${k === 'cron' ? 'Custom schedule' : k === 'test' ? 'Days between restore tests' : 'Backups to keep'}: ${errs[k]}` }));
			await tick();
			alerts?.focus();
			return;
		}
		busy = true;
		alert = null;
		links = [];
		status = 'Saving…';
		const sent = scheduleForm();
		try {
			const out = await runAction<ScheduleOutput>('backups.schedule_set', { service: ref, schedule: want, timezone: tz.trim() || 'UTC', keep: k, restore_test_days: days });
			status = out.schedule ? `Saved. The next backup runs at ${absolute(out.next_run)}.` : 'Saved. Scheduled backups are off.';
			busy = false;
			scheduleFilled = sent;
			await load();
			if (scheduleForm() !== sent) status += LATER;
		} catch (err) {
			status = '';
			alert = err instanceof ApiError ? err.message : 'The schedule could not be saved.';
			busy = false;
			await tick();
			alerts?.focus();
		}
	}

	const LATER = ' What you changed while it was saving is not saved yet.';
	async function saveTarget(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		alert = null;
		links = [];
		status = 'Saving the target…';
		const sent = targetChoice;
		try {
			const out = await runAction<TargetUse>('backups.target_use', { service: ref, id: Number(targetChoice) }, giveUpAfter(30_000));
			busy = false;
			targetFilled = sent;
			targetStale = !(await load());
			status = `Saved.${targetStale ? ' Reload the page to confirm where new backups go.' : ` New backups go to ${list?.target_name ?? 'the chosen target'}.`}${targetChoice === sent ? '' : LATER}${leftWords(out.left)}`;
			await focusStatus();
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) {
				busy = false;
				throw err;
			}
			// still busy while it reads again: what was chosen and typed stays
			await load();
			busy = false;
			alert = err.code === 'network' ? unknownOutcome('look at the target shown before saving again') : err.message;
			await tick();
			alerts?.focus();
		}
	}

	// The two buttons that queue a job: a backup, and a restore test of the newest backup.
	async function queue(action: 'backups.run' | 'backups.test_restore') {
		if (busy) return;
		const what = action === 'backups.run' ? 'backup' : 'restore test';
		busy = true;
		alert = null;
		status = `Queuing a ${what}…`;
		try {
			const out = await runAction<Queued>(action, { service: ref });
			status = action === 'backups.run' ? `Backup queued (job ${out.job}). It runs when the database has no other job; choose Refresh to see it.` : `Restore test queued (job ${out.job}). The live database is not touched; choose Refresh to see the result.${out.note ? ` ${out.note}` : ''}`;
			busy = false;
			await load();
		} catch (err) {
			status = '';
			busy = false;
			alert = err instanceof ApiError ? err.message : `The ${what} could not be queued.`;
			await tick();
			alerts?.focus();
		}
	}

	async function restore(b: Backup) {
		const r = await formDialog?.ask({
			title: `Restore ${ref} from backup ${b.id}?`,
			lines: [
				`The database's current data is replaced by the backup from ${absolute(b.started_at)}. A new backup of the current data is taken first and verified; if that fails, nothing is restored.`,
				...(db?.engine === 'postgres' ? ['The backup is loaded with all rights: code in it that another database user wrote runs with them too. Restore only backups you trust.'] : []),
				'Connections may fail while the restore runs.'
			],
			label: `Type ${ref} to confirm`,
			value: '',
			confirm: `Restore ${ref}`,
			match: ref,
			invalid: `Type ${ref} exactly as shown, then choose Restore ${ref}.`,
			confirmHint: `Restore ${ref} works once the name above matches exactly.`,
			danger: true
		});
		if (!r?.ok) {
			status = 'Cancelled. Nothing was restored.';
			return;
		}
		status = 'Queuing the restore…';
		try {
			const out = await runAction<Queued>('backups.restore', { service: ref, backup: b.id }, undefined, ref);
			status = `Restore queued (job ${out.job}). A backup of the current data runs first. Choose Refresh to follow it.${out.note ? ` ${out.note}` : ''}`;
			await load();
		} catch (err) {
			status = '';
			alert = err instanceof ApiError ? err.message : 'The restore could not be queued.';
			await tick();
			alerts?.focus();
		}
	}
</script>

<svelte:head>
	<title>{ref} · Databases · ServerDock</title>
</svelte:head>

<DatabaseHead {db} state={serviceState} tab="">
	{#snippet extra()}
		{#if !screen.wide && db && environment && !preview}<EnvironmentSwitcher project={page.params.project ?? ''} app={page.params.name ?? ''} current={environment} database />{/if}
	{/snippet}
	{#snippet actions()}
		<RefreshButton onclick={() => (void pooler?.load(), void access?.load(), void load(true))} />
	{/snippet}
</DatabaseHead>

<Alerts error={alert ?? loadError} {links} {status} bind:this={alerts} />

{#if open}
	<div class="banner" data-testid="database-open"><p><StatusIcon name="error" /> <strong>Urgent:</strong> {DATABASE_OPEN}</p></div>
{:else if unchecked}
	<div class="banner" data-testid="database-unchecked"><p><StatusIcon name="warn" /> {DATABASE_UNCHECKED}</p></div>
{/if}

{#if db?.problem}
	<p class="banner" role="note"><StatusIcon name="error" /> {db.problem}</p>
{/if}

{#if list?.attention === 'restore_interrupted'}
	<p class="banner" role="note"><StatusIcon name="error" /> A restore did not finish, so the database may be partly restored. Restore again, or restore the backup taken just before it.</p>
{/if}

<div class="duo">
	{#if db}
		<Card id="connect" title="Connect">
			<dl class="kv">
				<dt>Host</dt>
				<dd><code>{db.host}</code> (from services of project {page.params.project})</dd>
				<dt>Port</dt>
				<dd><code>{db.port}</code>{#if db.engine === 'clickhouse'}{' '}(native protocol; the HTTP interface is on port 8123){/if}</dd>
				{#if db.db_name}<dt>Database</dt><dd><code>{db.db_name}</code></dd>{/if}
				{#if db.user}<dt>User</dt><dd><code>{db.user}</code></dd>{/if}
				<dt>Password</dt>
				<dd>In the secret variable <code>{db.password_variable}</code>: {#if may}<a href="/services/{ref}/environment">reveal it on the service's Environment page</a>{:else}showing it needs an administrator{/if}</dd>
				<dt>Connection string</dt>
				<dd><code class="wrap">{db.url}</code></dd>
			</dl>
		</Card>
	{/if}

	{#if db?.upgrade_to || db?.undo_to || db?.upgrade}
		<DatabaseUpgrade
			{db}
			onstatus={(s) => ((alert = null), (links = []), (status = s))}
			onalert={showAlert}
			onchanged={async () => void (await load())}
		/>
	{/if}

	{#if may && db}
		<DatabaseAccess
			bind:this={access}
			database={ref}
			engine={db.engine}
			onstatus={(s) => ((alert = null), (links = []), (status = s))}
			onalert={showAlert}
		/>
	{/if}

	{#if may && db?.engine === 'postgres'}
		<PoolerCard
			bind:this={pooler}
			database={ref}
			onstatus={(s) => ((alert = null), (links = []), (status = s))}
			onalert={showAlert}
		/>
	{/if}

	<Card id="schedule" title="Backup schedule">
		{#if list && !list.target}
			<p><StatusIcon name="warn" /> No backup target is saved, so backups cannot run. {#if may}<a href="/settings/backups/storage">Set one in Settings › Backups › Storage</a>.{:else}An administrator has to set one.{/if}</p>
		{/if}
		{#if targetStale}
			<p>Where new backups go is not known: reload the page.</p>
		{:else if list?.target}
			<p class="wrap">New backups go to <strong>{list.target_name}</strong>{list.target_chosen ? '' : ' (the default)'}.</p>
			{#if list.target_warning}<p class="wrap"><StatusIcon name="warn" /> {list.target_warning}</p>{/if}
		{/if}
		{#if may && targets.length > 1}
			<form onsubmit={saveTarget} data-hold={busy}>
				<TargetSelect id="sch-target" bind:value={targetChoice} {targets} keep={list?.keep} />
				<div class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Save target</button></div>
			</form>
		{/if}
		{#if !may}
			{#if list}<p>{list.schedule ? `${scheduleWords(list.schedule)} (${list.timezone || 'UTC'}), keeping ${list.keep}.` : 'No schedule.'}{list.next_run ? ` Next scheduled backup: ${absolute(list.next_run)}.` : ''}</p>{/if}
			<p class="hint">Changing the schedule, backing up now, testing and restoring need an administrator.</p>
		{:else if preview}
			<p class="hint">A preview's database is not backed up.</p>
		{:else}
		<form class="fcols" onsubmit={saveSchedule} novalidate data-hold={busy}>
			<fieldset class="when">
				<legend>When to back up</legend>
				{#each PRESETS as p (p.id)}
					<label class="opt"><input type="radio" name="when" value={p.id} bind:group={choice} /> <span>{p.label}{#if p.hint}<span class="oh">{' '}({p.hint})</span>{/if}</span></label>
				{/each}
				<label class="opt"><input type="radio" name="when" value="custom" bind:group={choice} aria-controls="sch-custom" /> <span>Custom (cron)</span></label>
			</fieldset>
			<div id="sch-custom">
			{#if choice === 'custom'}
				<Field id="sch-cron" label="Custom schedule (cron)" bind:value={cron} error={schedErrors.cron} hint="Five fields, for example 30 3 * * * for 03:30 every day, or @daily." autocomplete="off" />
			{/if}
			</div>
			<Field id="sch-tz" label="Timezone" bind:value={tz} hint="The times above are in this timezone: an IANA name, for example UTC or Europe/Berlin." autocomplete="off" />
			<Field id="sch-keep" label="Backups to keep" bind:value={keep} error={schedErrors.keep} inputmode="numeric" hint="Scheduled and manual backups beyond this number are deleted from the target after each backup." />
			<Field id="sch-test" label="Days between restore tests" bind:value={testDays} error={schedErrors.test} inputmode="numeric" hint="When the last test is this old, the next scheduled backup is restored into a temporary database, read back and removed. It needs free memory and disk space. 0 is off." autocomplete="off" />
			{#if list?.next_run}<p>Next scheduled backup: {absolute(list.next_run)}.</p>{/if}
			<div class="actions">
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save schedule</button>
				<button type="button" onclick={() => queue('backups.run')} aria-disabled={busy || (list && !list.target) ? 'true' : undefined}>Back up now</button>
			</div>
		</form>
		{/if}
	</Card>

	<Card id="backups" title="Backups" wide>
		{#if list}
			{const t = $derived(list.restore_test)}
			<p class="tested"><StatusIcon name={t?.state === 'failed' ? 'error' : t?.state === 'passed' ? 'ok' : 'info'} /> <span>{testWords(t, loadedAt)}</span></p>
			{#if may && !preview}
				<div class="actions test">
					<button type="button" onclick={() => queue('backups.test_restore')} aria-disabled={busy || !list.target ? 'true' : undefined}>Test a restore now</button>
					{#if loadable}<button type="button" onclick={() => loaded?.state !== 'running' && loader?.open()} aria-disabled={loaded?.state === 'running' ? 'true' : undefined} aria-describedby={loaded?.state === 'running' ? 'load-now' : undefined}>Load a dump</button>{/if}
				</div>
			{/if}
			{#if loaded}
				<LoadStatus load={loaded} database id="load-now" backup={!!before} />
				{#if incomplete && before}
					<div class="actions"><button type="button" onclick={() => restore(before!)}>Put back the backup from {absolute(before.started_at)}</button></div>
				{/if}
				{#if stillStopped.length}
					<p class="wrap"><StatusIcon name="warn" /> Left stopped by the load: {stillStopped.map((s) => s.ref).join(', ')}.</p>
					<div class="actions loadend"><button type="button" onclick={startAgain} aria-disabled={starting ? 'true' : undefined}>Start them anyway</button></div>
				{/if}
			{/if}
			<ResponsiveTable
				caption="Backups"
				hideCaption
				columns={[
					{ key: 'id', label: 'Backup' },
					{ key: 'state', label: 'State', phone: 'state' },
					{ key: 'kind', label: 'Kind', phone: 'row' },
					{ key: 'size', label: 'Size', phone: 'row' },
					{ key: 'when', label: 'Started', phone: 'detail' },
					...(may ? [{ key: 'action', label: 'Action', phone: 'actions' }] : [])
				]}
				rows={list.backups}
				rowKey={(b) => b.id}
				rowLabel={(b) => `Backup ${b.id}`}
				empty="No backups yet. Choose Back up now, or save a schedule."
			>
				{#snippet phone(b)}
					{const s = $derived(backupState(b.state))}
					<Line about="for backup {b.id}" facts={[kindWord(b.kind), size(b.stored_bytes), absolute(b.started_at)]}>
						{#snippet name()}Backup {b.id}{/snippet}
						{#snippet badge()}<Badge symbol={b.state === 'missing' ? '⊘' : s.symbol} icon={b.state === 'missing' ? undefined : s.icon} word={s.word} tone={s.tone} />{/snippet}
						{#snippet note()}
							{#if b.state === 'missing'}Removed outside ServerDock, or the target changed. No restore.{' '}{/if}{#if b.error}{b.error}{' '}{/if}{#if b.error?.startsWith(LOCK_WAIT)}<GuideLink href={LOCKED_BACKUP_URL} about="a backup that waits for a locked table" />{/if}
						{/snippet}
						{#snippet action()}{#if may && b.state === 'verified'}<button type="button" class="line-button" onclick={() => restore(b)}>Restore<span class="sr"> backup {b.id}</span></button>{/if}{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(b, key)}
					{#if key === 'id'}
						{b.id}
					{:else if key === 'state'}
						{const s = $derived(backupState(b.state))}
						{#if b.state === 'missing'}
							<span class="gone"
								><svg class="goneicon" viewBox="0 0 16 16" aria-hidden="true" focusable="false"><circle cx="8" cy="8" r="6.75" /><path d="M3.3 12.7 12.7 3.3" /></svg>{s.word}</span
							>
							<p class="small">Removed outside ServerDock, or the target changed.</p>
						{:else}
							<Badge symbol={s.symbol} icon={s.icon} word={s.word} tone={s.tone} />
						{/if}
						{#if b.error}<p class="small">{b.error}</p>{/if}
						{#if b.error?.startsWith(LOCK_WAIT)}<GuideLink href={LOCKED_BACKUP_URL} about="a backup that waits for a locked table" />{/if}
					{:else if key === 'kind'}
						{kindWord(b.kind)}
					{:else if key === 'size'}
						{size(b.stored_bytes)}
					{:else if key === 'when'}
						{absolute(b.started_at)}
					{:else if b.state === 'verified'}
						<button type="button" onclick={() => restore(b)}>Restore<span class="sr"> backup {b.id}</span></button>
					{:else}
						<span class="small">{b.state === 'missing' ? 'No restore' : 'none'}</span>
					{/if}
				{/snippet}
			</ResponsiveTable>
		{:else if !loadError}
			<p>Loading…</p>
		{/if}
	</Card>

	{#if list && list.restores.length > 0}
		<Card id="restores" title="Restores">
			<ul class="rows restores">
				{#each list.restores as r (r.id)}
					{const s = $derived(backupState(r.state))}
					<li>
						<Badge symbol={s.symbol} icon={s.icon} word={s.word} tone={s.tone} /> From backup {r.backup}, {absolute(r.started_at)}{#if r.pre_backup}; backup {r.pre_backup} was taken just before{/if}.
						{#if r.error}<p class="small">{r.error}</p>{/if}
					</li>
				{/each}
			</ul>
		</Card>
	{/if}
</div>

<FormDialog bind:this={formDialog} />
{#if loadable && db}
	<LoadDialog bind:this={loader} service={ref} engine={db.engine} apps={appsOfProject} onqueued={(m) => ((alert = null), (status = m), void load())} oncancelled={(m) => ((alert = null), (status = m))} />
{/if}
<ConfirmDialog bind:this={confirm} />

<style>
	.when {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
	}
	.when legend {
		font-weight: 600;
		padding: 0;
		margin-bottom: 0.25rem;
	}
	.opt {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.opt input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.oh {
		color: var(--muted);
	}
	.wrap {
		overflow-wrap: anywhere;
	}
	.tested {
		overflow-wrap: anywhere;
	}
	/* Air between "Test a restore now" and the table's head. */
	.test {
		margin-bottom: 1rem;
	}
	/* "Gone from the bucket": a circle with a slash (decoration) and the words (plan 0026 C mockup). */
	.gone {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 600;
	}
	.goneicon {
		width: 1rem;
		height: 1rem;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.6;
		stroke-linecap: round;
	}
	/* A restore is one sentence led by its state badge, not the symbol-column grid of .rows. */
	.loadend {
		margin-bottom: 1rem;
	}
	.restores > li {
		display: block;
	}
</style>
