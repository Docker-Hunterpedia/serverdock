<script lang="ts">
	import Line from '../../../../../../../lib/Line.svelte';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	// Service > Environment (plan 0005 step 13). The rows are loaded once when the page opens (services.env_get);
	// nothing polls. The variables are one text, NAME=value on each line. A saved secret's value is never in it: Show
	// puts the value in this page's memory only, and Hide, a save, a reload or leaving the page forgets it.
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction } from '../../../../../../../lib/api';
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfigFiles from '../../../../../../../lib/ConfigFiles.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import EnvImport from '../../../../../../../lib/EnvImport.svelte';
	import EnvText from '../../../../../../../lib/EnvText.svelte';
	import Icon from '../../../../../../../lib/Icon.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import { copyText } from '../../../../../../../lib/copy';
	import {
		contextVars,
		ENV_DOCS_URL,
		ENV_RECOVER_DOCS_URL,
		changeCount,
		changeText,
		checkRows,
		copyableChanges,
		mapServerError,
		rowsFrom,
		varsFor,
		type EnvGet,
		type EnvRevealOutput,
		isKept,
		type EnvRow,
		type EnvSetOutput
	} from '../../../../../../../lib/env';
	import { errorLinks, lineErrors, putImport, putValues, rowsFromText, textFrom, type LineError, type Marks } from '../../../../../../../lib/envtext';
	import { getConfigFile, fromWords, type ConfigFile } from '../../../../../../../lib/configfile';
	import { can, isAdmin } from '../../../../../../../lib/me.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { loadErrorMessage, notDone, strategyConsequence } from '../../../../../../../lib/services';

	const ctx = useService();
	// A member reads the names and the plain values; changing them, and showing a secret, is an administrator's (plan 0039).
	const may = can('services.env_set');
	const svc = $derived(ctx.service!);

	let importer: EnvImport | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();

	let env: EnvGet | undefined = $state();
	let loadError: string | null = $state(null);
	// The text is what the user edits; the rows are read from it. loadedRows and loadedText are what is saved.
	let text = $state('');
	let loadedText = $state('');
	let loadedRows: EnvRow[] = $state.raw([]);
	let marks: Marks = $state.raw({});
	const read = $derived(rowsFromText(text, loadedRows, marks));
	const rows = $derived(read.rows);
	let errors: LineError[] = $state([]);
	let hidden = $state(true);
	/** The one saved secret that is shown, and the one chosen in the list. */
	let shown: { name: string; value: string } | undefined = $state();
	let pick = $state('');
	let busy = $state(false);
	/** The state after the last save: something to deploy, or nothing. Cleared by the next edit. */
	let saved: { version: number; applied: boolean } | undefined = $state();
	/** Another save won (409): the version found now. */
	let conflictAt: number | undefined = $state();
	// The page's one persistent status region, visually hidden: Reveal says "Value shown", Copy "Copied", Hide clears it.
	let live = $state('');
	let liveEl: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;

	const lost = $derived(!!env?.lost || !!svc.env_lost);
	const liveDeploy = $derived(ctx.live);
	const base = $derived(env?.version ?? 0);
	const changes = $derived(changeCount(rows, loadedRows));
	const dirty = $derived(text !== loadedText || changes.changed > 0);
	/** Asked by a dialog around this page before it closes. */
	export const unsaved = () => dirty;
	/** Saved secrets that the text still keeps: these can be shown. */
	const secrets = $derived(rows.filter(isKept).map((r) => r.name));

	async function load(signal?: AbortSignal): Promise<boolean> {
		try {
			const out = await runAction<EnvGet>('services.env_get', { service: ctx.ref }, signal);
			env = out;
			loadedRows = rowsFrom(out.vars);
			text = loadedText = textFrom(loadedRows);
			marks = {};
			errors = [];
			shown = undefined;
			conflictAt = undefined;
			loadError = null;
			return true;
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
			return false;
		}
	}

	// serverdock.toml gives some variables a default: removing one here brings the file's value back.
	let config: ConfigFile | undefined = $state();
	const fileVars = $derived([...(config?.live?.keys ?? []), ...(config?.live?.not_used ?? []).map((n) => n.key)].filter((k) => k.startsWith('env.')).map((k) => k.slice(4)));
	onMount(() => {
		if (isAdmin())
			void getConfigFile(ctx.ref).then(
				(c) => (config = c),
				() => undefined
			);
		ctrl = new AbortController();
		void load(ctrl.signal);
	});
	/** Nothing a secret was shown in, or typed into, outlives the page: not through a Back that restores it, nor a reload. */
	function forget() {
		shown = undefined;
		text = putValues(text, rows.filter((r) => r.secret && !isKept(r)).map((r) => ({ name: r.name, value: '' })));
	}
	onDestroy(() => {
		ctrl?.abort();
		shown = undefined;
	});
	beforeNavigate((nav) => {
		confirmDialog?.close();
		if (nav.willUnload) forget();
	});
	$effect(() => {
		window.addEventListener('pagehide', forget);
		return () => window.removeEventListener('pagehide', forget);
	});

	function say(message: string) {
		live = '';
		void tick().then(() => (live = message));
	}

	const edited = () => {
		errors = [];
		saved = undefined;
	};

	// ---- Show, Hide, Copy a saved secret ----------------------------------------------
	async function reveal() {
		if (shown) {
			shown = undefined;
			live = '';
			return;
		}
		const name = secrets.includes(pick) ? pick : secrets[0];
		const ref = ctx.ref;
		try {
			const out = await runAction<EnvRevealOutput>('services.env_reveal', { service: ref, name });
			if (ref !== ctx.ref) return;
			shown = { name, value: out.value };
			// Focus is where it was: the button is the same node, now labelled Hide.
			say(out.version !== base ? `Value shown, from version ${out.version}, which is newer than the version you opened.` : 'Value shown');
		} catch (e) {
			await ctx.fail(e);
		} finally {
		}
	}
	async function copyValue() {
		if (!shown) return;
		say((await copyText(shown.value)) ? 'Copied' : 'Could not copy. Select the value and copy it yourself.');
	}

	// ---- Save ------------------------------------------------------------------------
	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !ctx.idle()) return;
		if (nothingToSave) return; // the button says so
		errors = lineErrors(read, checkRows(rows));
		if (errors.length) {
			const n = errors.length;
			await ctx.alert(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved. Fix ${n === 1 ? 'it' : 'them'} and save again.`, errorLinks('env-text', errors));
			return;
		}
		busy = true;
		const ref = ctx.ref;
		const sentVersion = base;
		ctx.say('Saving the variables…');
		try {
			const out = await runAction<EnvSetOutput>('services.env_set', { service: ref, base_version: sentVersion, vars: varsFor(rows) });
			if (ref !== ctx.ref) return;
			await ctx.load(false);
			await load();
			const n = out.version;
			saved = { version: n, applied: out.applied };
			ctx.say(
				out.notice === 'No changes.'
					? `No changes: these are the variables already saved${n ? ` as version ${n}` : ''}.`
					: out.applied
						? `Saved. These are the variables the live deploy${liveDeploy ? ` #${liveDeploy.number}` : ''} already runs, so there is nothing to deploy.`
						: `Saved as version ${n}. Deploy to apply.`
			);
		} catch (err) {
			if (ref !== ctx.ref) return;
			await failSave(err);
		} finally {
			busy = false;
		}
	}

	async function failSave(err: unknown) {
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) {
			await ctx.fail(err);
			return;
		}
		if (err.status === 409) {
			// Somebody else saved first. What was typed stays; the current version is read for the message.
			let now: number | undefined;
			try {
				now = (await runAction<EnvGet>('services.env_get', { service: ctx.ref })).version;
			} catch {
				now = undefined;
			}
			conflictAt = now ?? -1;
			await ctx.alert(
				`The variables were changed since you opened them (you opened version ${base}${now !== undefined ? `; it is now version ${now}` : ''}). Your typed changes are kept below and are not saved.`,
				[{ id: 'env-reload', text: 'Go to Reload variables' }]
			);
			return;
		}
		if (err.code === 'network') {
			await ctx.alert('Not confirmed: could not reach the server, so ServerDock cannot say whether this was saved. What you typed is still here. Use Save variables to try again: if the first try did arrive, you will be told the variables changed.', [{ id: 'env-save', text: 'Go to Save variables' }]);
			return;
		}
		if (err.status === 400) {
			const m = mapServerError(err.message, rows);
			errors = [{ line: m.key ?? 0, text: m.key === null ? m.text : `${rows.find((r) => r.key === m.key)?.name}: ${m.text}` }];
			await ctx.alert(m.key === null ? 'The variables are too large or not valid. Nothing was saved.' : '1 problem. Nothing was saved. Fix it and save again.', errorLinks('env-text', errors));
			return;
		}
		await ctx.alert(notDone('Not saved: ', err));
	}

	// ---- 409: reload and copy -----------------------------------------------------------
	async function reload() {
		const c = changeText(changes);
		const ok = await confirmDialog?.ask({
			title: `Reload the variables of ${ctx.ref}?`,
			lines: [`This replaces what you typed with ${conflictAt && conflictAt > 0 ? `version ${conflictAt}, the current version` : 'the current version'}. Your typed changes are lost: ${c}.`],
			warnings: ['Typed secrets cannot be recovered.'],
			confirm: 'Reload and discard my changes',
			danger: true
		});
		if (!ok) return;
		ctx.clearMessages();
		if (await load()) {
			await tick();
			live = '';
			await tick();
			live = `Loaded version ${env?.version ?? 0}`;
			liveEl?.focus();
		} else await ctx.alert(loadError ?? 'Could not reload the variables.');
	}
	async function copyChanges() {
		say((await copyText(copyableChanges(rows))) ? 'Copied' : 'Could not copy. Select the values and copy them yourself.');
	}

	// ---- Deploy now ---------------------------------------------------------------------
	async function deployNow() {
		await ctx.deployNow();
		if (!ctx.error) saved = undefined;
	}

	const contextRows = $derived(contextVars(svc.environment));
	const columns = [
		{ key: 'name', label: 'Name' },
		{ key: 'value', label: 'Value', phone: 'row' }
	];
	const contextColumns = [
		{ key: 'name', label: 'Name' },
		{ key: 'value', label: 'Value', phone: 'row' }
	];
	const nothingToSave = $derived(!dirty && !(lost && rows.length > 0));

	const intro = $derived.by(() => {
		if (!may) return lost ? 'The saved variables cannot be read. An administrator has to enter them again.' : 'Changing variables, and showing a secret one, needs an administrator.';
		if (lost) return 'The saved variables cannot be read.';
		if (!liveDeploy) return base > 0 ? `○ Not deployed yet. These variables are saved as version ${base} and are used by the first deploy.` : '○ Not deployed yet. Variables you save are used by the first deploy.';
		if (base === 0) return `No variables are set. The live deploy #${liveDeploy.number} runs with none of your own.`;
		const lv = env?.live_version ?? 0;
		if (env?.applied) return `Version ${base} is the version deploy #${liveDeploy.number} is running.`;
		return `Version ${base} is saved. The live deploy #${liveDeploy.number} ${lv ? `still runs version ${lv}` : 'runs with none of your own variables'}.`;
	});
</script>

<ConfirmDialog bind:this={confirmDialog} />
<EnvImport
	bind:this={importer}
	{rows}
	onimport={(items, message) => {
		text = putImport(text, items);
		edited();
		ctx.say(message);
	}}
/>

<!-- The one persistent status region of this page, empty until something is said. Focus is moved here on purpose after a reload (the
     button that was pressed is gone and "Loaded version N" is said here, so the focused element is what is read). -->
<div role="status" class="sr" id="env-live" tabindex="-1" bind:this={liveEl}>{live}</div>

{#if env && !loadError && saved && !dirty && !saved.applied}
	<!-- What is saved is not live yet: the way to deploy it is the first thing on the page. -->
	<div class="saved panel strong" data-testid="env-saved">
		<Badge symbol="○" word="Not applied yet" />
		{#if !ctx.noStart}<button type="button" class="primary" onclick={deployNow} aria-disabled={ctx.busy ? 'true' : undefined} aria-describedby="deploy-now-why">Deploy now</button>{/if}
		<p id="deploy-now-why" class="hint">{liveDeploy ? `Starts a redeploy of the live version with these variables. ${strategyConsequence(svc.effective_strategy ?? svc.strategy)}` : 'Starts the first deploy with these variables.'}</p>
	</div>
{/if}

<div class="stack">
	<Card id="env" title="Environment variables" subpage>
		{#if fileVars.length && config?.live}
			<p class="note" data-testid="env-from-file">The live version's {fromWords(config.live)} gives these variables a default: <code>{fileVars.join(', ')}</code>. A value saved here wins; removing it brings the file's value back.</p>
		{/if}
		{#snippet actions()}{#if env && may}
			<button type="button" onclick={() => importer?.open()}>Import .env</button>
			<button type="button" class="eye" id="env-eye" aria-pressed={!hidden} aria-label="Show values" title={hidden ? 'Show the values' : 'Hide the values'} onclick={() => (hidden = !hidden)}><Icon name={hidden ? 'eye' : 'eyeoff'} /></button>
		{/if}{/snippet}
		{#if loadError}
			<p class="note" data-testid="env-load-error"><span aria-hidden="true">◌</span> Status unknown: could not load the variables. {loadError} Open this again to retry.</p>
		{:else if !env}
			<p class="note">Loading the variables…</p>
		{:else}
			{#if lost && may}
				<div role="alert" class="banner cardtext lost" data-testid="env-lost">
					<h3><StatusIcon name="error" /> The saved variables of this service are lost</h3>
					<p>ServerDock cannot read them: the key that sealed them is missing or changed, or the stored data is damaged. Deploys that need them are refused until you enter the variables again and save. Secrets cannot be recovered; get them from where you keep them.</p>
					<p><a class="docs" href={ENV_RECOVER_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about recovering variables (opens GitHub)</a></p>
				</div>
			{/if}
			<p class="note" data-testid="env-intro">{intro}</p>
			{#if !svc.database}
				<p class="note">A value can use a shared variable: <code>{`\${{project.NAME}}`}</code> or <code>{`\${{environment.NAME}}`}</code>, set on the <a href="/projects/{encodeURIComponent(svc.project)}/variables">project's Variables tab</a>.</p>
			{/if}

			{#if !may}
				{#if !lost}<ResponsiveTable caption="Environment variables of {ctx.ref}" hideCaption {columns} rows={env.vars} rowKey={(v: { name: string }) => v.name} rowLabel={(v: { name: string }) => v.name} empty="No variables.">
					{#snippet phone(v: EnvGet['vars'][number])}
						<Line facts={[v.secret ? 'Secret, hidden' : v.value]}>
							{#snippet name()}<code>{v.name}</code>{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(v: EnvGet['vars'][number], key: string)}
						{#if key === 'name'}<code class="wrap">{v.name}</code>{:else if v.secret}<span class="muted">Secret, hidden</span>{:else}<code class="wrap">{v.value}</code>{/if}
					{/snippet}
				</ResponsiveTable>{/if}
			{:else}
			<form novalidate onsubmit={save} data-hold={busy}>
				<EnvText bind:text bind:marks {read} idp="env" label="Environment variables of {ctx.ref}" {hidden} {errors} onedit={edited} />
				{#if loadedRows.length === 0}<p class="hint" data-testid="env-empty">No variables yet. They are the settings your app reads from its environment, such as <code>DATABASE_URL</code>. <a class="docs" href={ENV_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about environment variables (opens GitHub)</a></p>{/if}
				{#if secrets.length}
					<div class="reveal" data-testid="env-secrets">
						<div class="txt">
							<b>Saved secrets</b>
							<span class="hint" id="env-secret-hint">Dots in the text stand for a saved value: leave them to keep it, or type over them to replace it.</span>
						</div>
						<div class="acts">
							<label class="sr" for="env-secret">Saved secret</label>
							<select id="env-secret" bind:value={() => (secrets.includes(pick) ? pick : secrets[0]), (v) => ((pick = v), (shown = undefined))}>{#each secrets as n (n)}<option>{n}</option>{/each}</select>
							<button type="button" id="env-reveal" onclick={reveal} aria-describedby="env-secret-hint">{shown ? 'Hide' : 'Show'}</button>
						</div>
						{#if shown}
							<div class="shownval">
								<label for="env-shown">Value of {shown.name} (read-only, shown)</label>
								<textarea id="env-shown" readonly rows={Math.min(8, shown.value.split('\n').length)} spellcheck="false" autocomplete="off" value={shown.value}></textarea>
								<button type="button" onclick={copyValue}>Copy<span class="sr"> {shown.name}</span></button>
								<p class="hint">Shown until you choose Hide or leave this page. Never stored in the browser. Clipboard history apps may keep a copy of what you copy.</p>
							</div>
						{/if}
					</div>
				{/if}
				{#if conflictAt !== undefined}
					<p class="hint">Reload asks first, because it discards what you typed. Copy my changes copies the names and plain values you typed as text; typed secrets are left out of the copy and are lost on reload.</p>
				{/if}
				<div class="save">
					<p class="hint" id="env-why">{dirty ? `Not saved: ${changeText(changes) === 'nothing' ? 'only the layout of the text changed' : changeText(changes)}.` : 'Nothing to save yet.'}</p>
					{#if conflictAt !== undefined}
						<button type="button" id="env-reload" onclick={reload}>Reload variables…</button>
						<button type="button" onclick={copyChanges}>Copy my changes (secrets not included)</button>
					{/if}
					<button type="submit" id="env-save" class="primary" aria-disabled={busy || ctx.busy || nothingToSave ? 'true' : undefined} aria-describedby="env-why">{busy ? 'Saving…' : lost ? 'Save these variables' : 'Save variables'}</button>
				</div>
			</form>
			{/if}
		{/if}
	</Card>
</div>

<ConfigFiles {ctx} />

<details class="more after" id="env-ctx">
	<summary>Set by ServerDock ({contextRows.length})</summary>
	<p class="hint">Read-only. These are added to every container after your variables, and cannot be changed or removed. Names starting with <code>SD_</code> are reserved.</p>
	<ResponsiveTable caption="Variables set by ServerDock" hideCaption columns={contextColumns} rows={contextRows} rowKey={(r: { name: string }) => r.name} rowLabel={(r: { name: string }) => r.name} empty="None.">
		{#snippet phone(r: { name: string; value: string; note?: string })}
			<Line facts={[r.value, r.name === 'SD_ENV' && r.note]}>
				{#snippet name()}<code>{r.name}</code>{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(r: { name: string; value: string; note?: string }, key: string)}
			{#if key === 'name'}<code>{r.name}</code>{:else if r.name === 'SD_ENV'}<code>{r.value}</code><span class="small">{r.note}</span>{:else}{r.value}{/if}
		{/snippet}
	</ResponsiveTable>
</details>

<style>
	.after {
		margin-top: 1.125rem;
	}
	.muted {
		color: var(--muted);
	}
	.wrap {
		overflow-wrap: anywhere;
		white-space: pre-wrap;
	}
	.saved {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 1rem;
		padding: 0.875rem 1.125rem;
		margin: 0 0 1.125rem;
	}
	.saved .hint {
		margin: 0;
		flex: 1 1 100%;
	}
	.eye {
		display: grid;
		place-items: center;
		width: var(--target);
		min-width: 0;
		padding: 0;
	}
	/* What can be done with a saved secret, on one line under the text. */
	.reveal .acts {
		min-width: 0;
		max-width: 100%;
	}
	.reveal {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem 1.5rem;
		margin: 1rem 0 0;
		padding: 0.875rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
	}
	.reveal .txt {
		flex: 1 1 18rem;
		min-width: 0;
	}
	.reveal .hint {
		display: block;
		margin: 0;
	}
	.reveal select {
		min-width: 0;
		max-width: min(16rem, 100%);
		min-height: var(--target);
		padding: 0 0.5rem;
		font: inherit;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	.shownval {
		flex: 1 1 100%;
		display: grid;
		justify-items: start;
		gap: 0.5rem;
	}
	.shownval label {
		font-weight: 600;
	}
	.shownval textarea {
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: 0.875rem/1.5 var(--mono);
		color: var(--text);
		background: var(--surface-soft);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	.save {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 0.5rem;
		margin: 1rem 0 0;
		padding: 1rem 0 0;
		border-top: 1px solid var(--line);
	}
	.save .hint {
		flex: 1 1 14rem;
		margin: 0;
	}
	.docs {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	#env-live:focus {
		outline: none;
	}
</style>
