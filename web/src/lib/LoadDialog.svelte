<script lang="ts">
	// "Load a dump" and "Load files" (plan 0057): choose a file, send it, read what the server found in it, and only then
	// say what happens. Closing the dialog before the button gives the file up. Nothing is ever said as done here: the
	// button queues a job, and the page shows how it went.
	import { onDestroy, tick } from 'svelte';
	import { beforeNavigate, goto } from '$app/navigation';
	import { ApiError, Cancelled, giveUpAfter, putFile, runAction, setStepUpHandler, withStepUp, type ActionInput } from './api';
	import type { components } from './api-types';
	import { size } from './databases';
	import Dialog from './Dialog.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import GuideLink from './GuideLink.svelte';
	import { DUMP_HELP, lastLoad, type Findings } from './loads';
	import StatusIcon from './StatusIcon.svelte';
	import StepUpDialog from './StepUpDialog.svelte';
	import { docUrl } from './site';

	/** An app of the project, for a load that stops the apps that use the database. */
	export type App = { service: string; uses: boolean; unknown: boolean };
	type Props = {
		service: string;
		/** Set: files into this volume. */
		volume?: string;
		/** The database's engine. */
		engine?: string;
		/** Asked when the file was checked: the apps that could use the database. */
		apps?: () => Promise<App[]>;
		onqueued: (message: string) => void;
		/** What became of an upload that was given up: said on the page, the dialog is gone by then. */
		oncancelled: (message: string) => void;
	};
	let { service, volume, engine = '', apps, onqueued, oncancelled }: Props = $props();

	const uid = $props.id();
	const stops = $derived(!volume && engine !== 'postgres');
	let dialog: Dialog | undefined = $state();
	let step = $state<'choose' | 'sending' | 'ready'>('choose');
	let file: File | undefined = $state();
	let sent = $state(0);
	let said = $state('');
	let error = $state('');
	let busy = $state(false);
	let upload = '';
	let ctrl: AbortController | undefined;
	let findings: Findings = $state({});
	let list: App[] = $state([]);
	let chosen: string[] = $state([]);
	let none = $state(false);
	let source = $state('');
	let strip = $state(true);
	let owner = $state('archive');
	let typed = $state('');
	let alert: HTMLParagraphElement | undefined = $state();
	let asking: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	/** The field each error belongs to; the alert at the top is for what the server answered. */
	let errors: { file?: string; source?: string; apps?: string; name?: string } = $state({});
	/** A request is with the server and closing has to say what becomes of it. */
	let queuing = $state(false);
	/** The file is on its way or checked: leaving, Escape and Cancel ask first. */
	const held = $derived(step !== 'choose');

	const percent = $derived(file?.size ? Math.min(100, Math.floor((sent / file.size) * 100)) : 0);

	export function open() {
		step = 'choose';
		file = undefined;
		sent = 0;
		said = error = typed = source = '';
		busy = none = false;
		findings = {};
		list = [];
		chosen = [];
		upload = '';
		errors = {};
		queuing = false;
		// While this dialog is open, a new code is asked for in it; the page's own way comes back after.
		if (!restore) {
			const before = setStepUpHandler(() => stepUp!.ask('Loading needs a new code from your authenticator app.', 'Confirm'));
			restore = () => setStepUpHandler(before);
		}
		dialog?.open();
	}
	let restore: (() => void) | undefined;
	function release() {
		restore?.();
		restore = undefined;
	}

	/** Tells the server to give an upload up, and says on the page how that went. */
	async function cancel(id: string, say: boolean) {
		try {
			await runAction('loads.cancel', { upload: id }, giveUpAfter(30_000));
			if (say) oncancelled('Upload cancelled. The file was deleted. Nothing was changed.');
		} catch {
			if (say) oncancelled('Upload stopped. Nothing was changed. The server deletes what it got within an hour.');
		}
	}
	/** Gives the file up: an upload that runs is cut, and the server is told. */
	function drop() {
		ctrl?.abort();
		const id = upload;
		upload = '';
		if (id) void cancel(id, true);
	}
	function closed() {
		release();
		asking?.close();
		drop();
	}
	onDestroy(closed);

	/** Asks before an upload, running or finished, is thrown away. */
	async function askStop(): Promise<boolean> {
		if (!held) return true;
		return !!(await asking?.ask({
			title: `Stop the upload of ${file?.name}?`,
			lines: [`${percent}% sent. What was sent is deleted, and nothing was changed.`],
			confirm: 'Stop the upload',
			danger: true
		}));
	}
	async function stop() {
		if ((await askStop()) && held && !queuing) dialog?.close();
	}
	/** Escape or Back while the dialog may not just close. */
	function refused() {
		if (queuing) said = 'The load is being queued. Wait for the answer.';
		else void stop();
	}

	let leaving = false;
	beforeNavigate((nav) => {
		if (leaving || (!held && !queuing)) return;
		if (nav.willUnload) return nav.cancel(); // the browser asks by itself (beforeunload below)
		const to = nav.to?.url;
		nav.cancel();
		if (!to || queuing) return void (said = 'The load is being queued. Wait for the answer.');
		void (async () => {
			if (!(await askStop())) return;
			leaving = true;
			dialog?.close();
			await goto(to);
			leaving = false;
		})();
	});
	$effect(() => {
		const warn = (e: BeforeUnloadEvent) => {
			if (held || queuing) e.preventDefault();
		};
		window.addEventListener('beforeunload', warn);
		return () => window.removeEventListener('beforeunload', warn);
	});

	async function fail(message: string) {
		error = message;
		await tick();
		alert?.focus();
	}
	/** One error at its field, which gets the focus. */
	async function wrong(field: keyof typeof errors, id: string, message: string) {
		errors = { [field]: message };
		await tick();
		document.getElementById(id)?.focus();
	}
	const words = (e: unknown, fallback: string) => (e instanceof ApiError ? e.message.charAt(0).toUpperCase() + e.message.slice(1) : fallback);

	function progress(bytes: number) {
		const before = percent;
		sent = bytes;
		// Said at each quarter, not at every step.
		if (percent >= 100 && before < 100) said = 'Sent. The server is reading the file.';
		else if (Math.floor(percent / 25) > Math.floor(before / 25)) said = `${Math.floor(percent / 25) * 25}% sent.`;
	}

	async function send(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const chosenFile = file;
		if (!chosenFile?.size) return wrong('file', `${uid}-file`, 'Choose a file that is not empty.');
		busy = true;
		error = '';
		errors = {};
		sent = 0;
		ctrl = new AbortController();
		const signal = ctrl.signal;
		said = 'Asking the server to take the file.';
		try {
			const out = await withStepUp(() => runAction<components['schemas']['LoadsBeginOutput']>('loads.begin', { service, name: chosenFile.name, bytes: chosenFile.size, ...(volume ? { volume } : {}) }, giveUpAfter(30_000)));
			// Closed while the server answered: the id it gave is given back.
			if (signal.aborted) return void cancel(out.upload, true);
			upload = out.upload;
			step = 'sending';
			said = 'Sending the file.';
			await tick();
			document.getElementById(`${uid}-sending`)?.focus();
			await putFile(`/api/v1/loads/${out.upload}`, chosenFile, progress, signal);
			// A large file is still being read when the answer comes (a proxy would end a longer request): ask until it is.
			let l = await lastLoad(service, volume, signal);
			while (l?.upload === upload && l.state === 'arriving' && !signal.aborted) {
				await new Promise((r) => setTimeout(r, 2000));
				l = await lastLoad(service, volume, signal);
			}
			if (signal.aborted) return;
			if (l?.upload === upload && l.state === 'failed' && l.message) throw new ApiError(400, 'load_refused', l.message);
			if (l?.upload !== upload || l.state !== 'ready') throw new ApiError(409, 'conflict', 'the server no longer has the file: send it again');
			findings = (l.findings ?? {}) as Findings;
			source = findings.databases?.length === 1 ? findings.databases[0] : '';
			strip = !!findings.volume?.top;
			owner = findings.volume?.owner ? 'volume' : 'archive';
			if (stops && apps) {
				list = await apps();
				chosen = list.filter((a) => a.uses).map((a) => a.service);
			}
			asking?.close();
			step = 'ready';
			said = 'Nothing was changed yet.';
			await tick();
			document.getElementById(`${uid}-ready`)?.focus();
		} catch (err) {
			if (signal.aborted) return;
			if (step === 'sending') {
				// The choice comes back with an empty file input: the file is not kept either, and nobody cancelled anything.
				file = undefined;
				const id = upload;
				upload = '';
				ctrl.abort();
				if (id) void cancel(id, false);
			} else drop();
			asking?.close();
			step = 'choose';
			said = '';
			await fail(err instanceof Cancelled ? 'No code was given. Nothing was sent.' : words(err, 'The file could not be sent. Nothing was changed.'));
		} finally {
			busy = false;
		}
	}

	async function load(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		errors = {};
		if (!volume) {
			if (findings.databases && findings.databases.length > 1 && !source) return wrong('source', `${uid}-source`, 'Choose which database of the file to load.');
			if (stops && !chosen.length && !none) return wrong('apps', `${uid}-apps`, 'Tick the apps that use the database, or confirm that no app does.');
			if (typed !== service) return wrong('name', `${uid}-confirm`, `Type ${service} exactly as shown.`);
		}
		busy = queuing = true;
		error = '';
		said = 'Queuing the load...';
		const id = upload;
		try {
			let job: number;
			if (volume) {
				const input: ActionInput<'volumes.load'> = { service, upload: id, strip_top: strip, owner };
				job = (await withStepUp(() => runAction<components['schemas']['VolumesLoadOutput']>('volumes.load', input, giveUpAfter(60_000)))).job;
			} else {
				const input: ActionInput<'databases.load'> = { service, upload: id, ...(source ? { source } : {}), ...(stops ? { stop: chosen, no_other_apps: none } : {}) };
				job = (await withStepUp(() => runAction<components['schemas']['DatabasesLoadOutput']>('databases.load', input, giveUpAfter(120_000), service))).job;
			}
			upload = '';
			queuing = false;
			dialog?.close();
			onqueued(volume ? `Load queued (job ${job}). Nothing new is in use: choose Refresh to see the new volume.` : `Load queued (job ${job}). It has not happened yet: choose Refresh to follow it.`);
		} catch (err) {
			said = '';
			await fail(err instanceof Cancelled ? 'No code was given. Nothing was queued.' : words(err, 'The load could not be queued.'));
		} finally {
			busy = queuing = false;
		}
	}
</script>

<Dialog bind:this={dialog} title={volume ? `Load files into ${volume} of ${service}` : `Load a dump into ${service}`} onclose={closed} dismissable={!held && !queuing} onrefuse={refused} wide headingFirst>
	<div class="guide"><GuideLink href={docUrl('guides/loading-data/')} about="loading data" /></div>
	<div role="status" class="sr">{said}</div>
	{#if error}<p class="error" role="alert" tabindex="-1" bind:this={alert}><StatusIcon name="error" /> {error}</p>{/if}

	{#if step === 'choose'}
		<form onsubmit={send} novalidate aria-busy={busy}>
			{#if volume}
				<p>Choose a <code>.tar</code> or <code>.tar.gz</code> file with the app's files. They go into a new volume; the app keeps its own until you switch.</p>
				<p class="hint">For example: <code>tar -czf files.tar.gz -C /path/to/folder .</code></p>
			{:else}
				<p>Choose a dump of one database. It may be gzipped. The file is checked before anything is changed.</p>
				{#if DUMP_HELP[engine]}<p class="hint">Make it with: <code>{DUMP_HELP[engine]}</code></p>{/if}
			{/if}
			<p class="field">
				<label for="{uid}-file">{volume ? 'Archive file' : 'Dump file'}</label>
				<input id="{uid}-file" type="file" aria-invalid={errors.file ? 'true' : undefined} aria-describedby={errors.file ? `${uid}-file-error` : undefined} onchange={(e) => ((file = e.currentTarget.files?.[0]), (errors = {}), (error = ''))} />
				{#if errors.file}<span id="{uid}-file-error" class="error">{errors.file}</span>{/if}
			</p>
			<div class="actions">
				<button type="button" onclick={() => dialog?.close()}>Cancel</button>
				<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Upload and check</button>
			</div>
		</form>
	{:else if step === 'sending'}
		<h3 id="{uid}-sending" tabindex="-1">{percent < 100 ? 'Sending the file' : 'Checking the file'}</h3>
		<p>{file?.name} ({size(file?.size)})</p>
		<p><progress max="100" value={percent < 100 ? percent : undefined} aria-label={percent < 100 ? 'Sent' : 'Checking the file'}></progress> {percent < 100 ? `${percent}%` : ''}</p>
		<p class="hint">Keep this page open. Nothing is changed by sending.</p>
		<div class="actions"><button type="button" onclick={stop}>Cancel the upload</button></div>
	{:else}
		<form onsubmit={load} novalidate aria-busy={busy}>
			<h3 id="{uid}-ready" tabindex="-1">The file was checked</h3>
			<p>{file?.name} ({size(file?.size)}{findings.unpacked && findings.unpacked !== file?.size ? `, ${size(findings.unpacked)} unpacked` : ''}){findings.version ? `, from version ${findings.version}` : ''}.</p>
			{#if !volume && !findings.unpacked}<p>Its size when unpacked is not known. Five times the file's size must be free on the server, and the disk is watched while it loads.</p>{/if}
			{#if findings.volume}
				<p>{findings.volume.entries} {findings.volume.entries === 1 ? 'entry' : 'entries'}{findings.volume.entries > findings.volume.names.length ? `; the first ${findings.volume.names.length}` : ''}:</p>
				<!-- svelte-ignore a11y_no_noninteractive_tabindex (a list that scrolls has to be reachable by keyboard) -->
				<ul class="names" tabindex="0" aria-label="Names in the archive">
					<!-- by place: an archive may hold a name twice -->
					{#each findings.volume.names as n, i (i)}<li><code><bdi>{n}</bdi></code></li>{/each}
				</ul>
				{#if findings.volume.top}
					<label class="opt"><input type="checkbox" bind:checked={strip} /> <span>Leave out the folder <code><bdi>{findings.volume.top}</bdi></code>, so its contents are at the top of the volume</span></label>
				{/if}
				<fieldset>
					<legend>Owner of the files</legend>
					{#if findings.volume.owner}
						<label class="opt"><input type="radio" name="{uid}-owner" value="volume" bind:group={owner} /> <span>Like the volume now ({findings.volume.owner})</span></label>
					{:else}
						<p class="hint">The files in the volume now do not have one owner that could be read.</p>
					{/if}
					<label class="opt"><input type="radio" name="{uid}-owner" value="archive" bind:group={owner} /> <span>As in the archive</span></label>
				</fieldset>
				<p>{service} keeps running on its own volume until you switch to the new one.</p>
			{:else}
				{#if findings.tables?.length}<p>Tables in the file: <bdi>{findings.tables.slice(0, 10).join(', ')}</bdi>{findings.tables.length > 10 ? ` and ${findings.tables.length - 10} more` : ''}.</p>{/if}
				{#each findings.warnings ?? [] as w (w)}<p class="banner">{w}</p>{/each}
				<ul>
					{#if findings.empty}
						<li>The database is empty. The file is loaded into it.</li>
						<li>{engine === 'postgres' ? 'If loading fails, the database stays empty.' : 'If loading fails, the database is made empty again.'}</li>
					{:else}
						<li><strong>Everything in {service} is replaced by the file.</strong> A backup is taken first; if that fails, nothing is changed.</li>
						<li>{engine === 'postgres' ? 'If loading fails, nothing is changed.' : 'If loading fails, the database is incomplete. Your apps stay stopped until you put the backup back.'}</li>
						<li>To go back afterwards: under Backups, choose Restore on the backup taken just before the load.</li>
					{/if}
					<li>Access from outside is turned off before loading, and stays off.</li>
					<li>A dump runs with all rights of the database: it can run commands inside the database's container. The check before loading catches mistakes, not attacks. Load only files you trust.</li>
					{#if engine === 'redis'}<li>The file can bring Redis functions with it. They run when your apps call them.</li>{/if}
					{#if engine === 'postgres'}<li>The old data stays in use until the file is loaded completely. What your apps write while this runs is not in the new data.</li>{/if}
				</ul>
				{#if findings.databases && findings.databases.length > 1}
					<p class="field">
						<label for="{uid}-source">Which database of the file</label>
						<select id="{uid}-source" bind:value={source} onchange={() => (errors = {})} aria-invalid={errors.source ? 'true' : undefined} aria-describedby={errors.source ? `${uid}-source-error` : undefined}>
							<option value="">Choose one</option>
							{#each findings.databases as d (d)}<option value={d}>{d}</option>{/each}
						</select>
						{#if errors.source}<span id="{uid}-source-error" class="error">{errors.source}</span>{/if}
					</p>
				{/if}
				{#if stops}
					<fieldset id="{uid}-apps" tabindex="-1" aria-describedby="{uid}-apps-hint{errors.apps ? ` ${uid}-apps-error` : ''}">
						<legend>Apps that use this database</legend>
						<p id="{uid}-apps-hint" class="hint">They are stopped before the backup and started again after the load, so they are down during both. Apps of other projects are not listed here: stop those yourself first.</p>
						{#each list as a (a.service)}
							<label class="opt"><input type="checkbox" value={a.service} bind:group={chosen} onchange={() => ((none = false), (errors = {}))} /> <span>{a.service}{a.unknown ? ' (not known: its variables could not be read)' : ''}</span></label>
						{/each}
						<label class="opt"><input type="checkbox" bind:checked={none} onchange={() => ((errors = {}), none && (chosen = []))} /> <span>No other app of this project uses it</span></label>
						{#if errors.apps}<p id="{uid}-apps-error" class="error">{errors.apps}</p>{/if}
					</fieldset>
				{/if}
				<Field id="{uid}-confirm" label="Type {service} to confirm" bind:value={() => typed, (v) => ((typed = v), (errors = {}))} error={errors.name} autocomplete="off" />
			{/if}
			<div class="actions">
				<button type="button" onclick={() => !queuing && stop()} aria-disabled={queuing ? 'true' : undefined}>Cancel</button>
				<button type="submit" class={volume ? 'primary' : 'danger-confirm'} aria-disabled={busy ? 'true' : undefined}>{volume ? 'Load into a new volume' : 'Load the dump'}</button>
			</div>
			{#if queuing}<p>Queuing the load...</p>{/if}
		</form>
	{/if}
</Dialog>
<ConfirmDialog bind:this={asking} />
<StepUpDialog bind:this={stepUp} />

<style>
	.guide {
		display: flex;
		justify-content: flex-end;
	}
	p,
	code {
		overflow-wrap: anywhere;
	}
	.field label {
		display: block;
		font-weight: 600;
	}
	.field input,
	.field select {
		width: 100%;
		min-height: var(--target);
	}
	progress {
		width: min(20rem, 100%);
	}
	.names {
		max-height: 10rem;
		overflow-y: auto;
	}
	fieldset {
		border: 0;
		margin: 0 0 1rem;
		padding: 0;
		min-width: 0;
	}
	legend {
		font-weight: 600;
		padding: 0;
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
		flex: none;
	}
</style>
