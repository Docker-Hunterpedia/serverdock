<script lang="ts">
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	// Service > Environment (plan 0005 step 13). The rows are loaded once when the page opens (services.env_get);
	// nothing polls. A saved secret's value is never in the page: Reveal asks for a fresh code, shows the value
	// in this page's memory only, and Hide, a save, a reload or leaving the page forgets it.
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../../../../../lib/api';
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfigFiles from '../../../../../../../lib/ConfigFiles.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import EnvImport from '../../../../../../../lib/EnvImport.svelte';
	import EnvEditor from '../../../../../../../lib/EnvEditor.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import StepUpDialog from '../../../../../../../lib/StepUpDialog.svelte';
	import { copyText } from '../../../../../../../lib/copy';
	import {
		contextVars,
		ENV_DOCS_URL,
		ENV_RECOVER_DOCS_URL,
		changeCount,
		changeText,
		checkRows,
		copyableChanges,
		envFieldId,
		hasProblems,
		mapServerError,
		rowsFrom,
		varsFor,
		type EnvGet,
		type EnvRevealOutput,
		type EnvRow,
		type EnvSetOutput,
		type RowErrors
	} from '../../../../../../../lib/env';
	import { getConfigFile, fromWords, type ConfigFile } from '../../../../../../../lib/configfile';
	import { can, isAdmin } from '../../../../../../../lib/me.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { loadErrorMessage, notDone, strategyConsequence } from '../../../../../../../lib/services';

	const ctx = useService();
	// A member reads the names and the plain values; changing them, and showing a secret, is an administrator's (plan 0039).
	const may = can('services.env_set');
	const svc = $derived(ctx.service!);

	let importer: EnvImport | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let stepUpFor = '';

	let env: EnvGet | undefined = $state();
	let loadError: string | null = $state(null);
	let rows: EnvRow[] = $state([]);
	let loadedRows: EnvRow[] = [];
	let errors: Record<number, RowErrors> = $state({});
	let showTyped = $state(false);
	let revealed: Record<string, string> = $state({});
	let busy = $state(false);
	/** The state after the last save: something to deploy, or nothing. Cleared by the next edit. */
	let saved: { version: number; applied: boolean } | undefined = $state();
	/** Another save won (409): the version found now. */
	let conflictAt: number | undefined = $state();
	let dirty = $state(false);
	let formError = $state('');
	// The page's one persistent status region, visually hidden: Reveal says "Value shown", Copy "Copied", Hide clears it.
	let live = $state('');
	let liveEl: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;

	const lost = $derived(!!env?.lost || !!svc.env_lost);
	const liveDeploy = $derived(ctx.live);
	const base = $derived(env?.version ?? 0);

	async function load(signal?: AbortSignal): Promise<boolean> {
		try {
			const out = await runAction<EnvGet>('services.env_get', { service: ctx.ref }, signal);
			env = out;
			rows = rowsFrom(out.vars);
			loadedRows = rowsFrom(out.vars);
			errors = {};
			revealed = {};
			dirty = false;
			conflictAt = undefined;
			formError = '';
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
		setStepUpHandler((why = stepUpFor, verb) => stepUp!.ask(why, verb));
		ctrl = new AbortController();
		void load(ctrl.signal);
		return () => setStepUpHandler(undefined);
	});
	/** Nothing a secret was shown in, or typed into, outlives the page: not through a Back that restores it, nor a reload. */
	function forget() {
		revealed = {};
		for (const r of rows) if (r.secret) r.value = '';
	}
	onDestroy(() => {
		ctrl?.abort();
		revealed = {};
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
		dirty = true;
		saved = undefined;
	};
	function clearError(key: number, field: 'name' | 'value') {
		const e = errors[key];
		if (!e || !(field in e)) return;
		const { [field]: _gone, ...rest } = e;
		errors = { ...errors, [key]: rest };
	}
	function fieldError(key: number, field: 'name' | 'value', text: string) {
		errors = { ...errors, [key]: { ...errors[key], [field]: text } };
		say(text);
		document.getElementById(envFieldId('env', key, field))?.focus();
	}

	// ---- Reveal, Hide, Copy ----------------------------------------------------------
	async function reveal(r: EnvRow) {
		if (r.name in revealed) return;
		stepUpFor = `to show ${r.name}`;
		const ref = ctx.ref;
		try {
			const out = await withStepUp(() => runAction<EnvRevealOutput>('services.env_reveal', { service: ref, name: r.name }));
			if (ref !== ctx.ref) return;
			revealed[r.name] = out.value;
			// Focus is where it was: the button is the same node, now labelled Hide.
			say(out.version !== base ? `Value shown, from version ${out.version}, which is newer than the version you opened.` : 'Value shown');
		} catch (e) {
			if (e instanceof Cancelled) {
				say('Cancelled. Nothing was shown.');
				return;
			}
			await ctx.fail(e);
		} finally {
			stepUpFor = '';
		}
	}
	function hide(r: EnvRow) {
		delete revealed[r.name];
		live = '';
	}
	async function copyValue(r: EnvRow) {
		const v = revealed[r.name];
		if (v === undefined) return;
		say((await copyText(v)) ? 'Copied' : 'Could not copy. Select the value and copy it yourself.');
	}

	// ---- Save ------------------------------------------------------------------------
	function summaryLinks(list: { key: number | null; field: 'name' | 'value' | 'form'; text: string }[]) {
		return list.map((p) => ({ id: p.key === null ? 'env-save' : envFieldId('env', p.key, p.field === 'form' ? 'value' : p.field), text: p.text }));
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !ctx.idle()) return;
		if (base === 0 && !lost && rows.length === 0) return; // nothing to save: the button says so
		const found = checkRows(rows);
		formError = found.form ?? '';
		errors = found.rows;
		if (hasProblems(found)) {
			const n = found.summary.length;
			await ctx.alert(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved. Fix ${n === 1 ? 'it' : 'them'} and save again.`, summaryLinks(found.summary));
			return;
		}
		busy = true;
		const ref = ctx.ref;
		const sentVersion = base;
		ctx.say('Saving the variables…');
		try {
			const out = await withStepUp(() => runAction<EnvSetOutput>('services.env_set', { service: ref, base_version: sentVersion, vars: varsFor(rows) }), `to save the variables of ${ref}`, 'Save variables');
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
		if (err instanceof Cancelled) return ctx.say('Cancelled. Nothing was saved. What you typed is still here.');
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
			if (m.key !== null) {
				errors = { ...errors, [m.key]: { ...errors[m.key], [m.field === 'name' ? 'name' : 'value']: m.text } };
				await ctx.alert('1 problem. Nothing was saved. Fix it and save again.', summaryLinks([{ ...m, text: `${rows.find((r) => r.key === m.key)?.name || 'Variable'}: ${m.text}` }]));
			} else {
				formError = m.text;
				await ctx.alert('The variables are too large or not valid. Nothing was saved.', [{ id: 'env-save', text: m.text }]);
			}
			return;
		}
		await ctx.alert(notDone('Not saved: ', err));
	}

	// ---- 409: reload and copy -----------------------------------------------------------
	async function reload() {
		const c = changeText(changeCount(rows, loadedRows));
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
		{ key: 'value', label: 'Value' }
	];
	const contextColumns = [
		{ key: 'name', label: 'Name' },
		{ key: 'value', label: 'Value' }
	];
	const nothingToSave = $derived(base === 0 && !lost && rows.length === 0);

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
<StepUpDialog bind:this={stepUp} />
<EnvImport
	bind:this={importer}
	{rows}
	onimport={(next, message) => {
		for (const r of next) if (r.replacing) delete revealed[r.name];
		rows = next;
		errors = {};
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
		{#snippet actions()}{#if env && may}<button type="button" onclick={() => importer?.open()}>Import .env</button>{/if}{/snippet}
		{#if loadError}
			<p class="note" data-testid="env-load-error"><span aria-hidden="true">◌</span> Status unknown: could not load the variables. {loadError} Use Refresh above, then reopen this page.</p>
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

			{#if !may}
				{#if !lost}<ResponsiveTable caption="Environment variables of {ctx.ref}" hideCaption {columns} rows={env.vars} rowKey={(v: { name: string }) => v.name} rowLabel={(v: { name: string }) => v.name} empty="No variables.">
					{#snippet cell(v: EnvGet['vars'][number], key: string)}
						{#if key === 'name'}<code class="wrap">{v.name}</code>{:else if v.secret}<span class="muted">Secret, hidden</span>{:else}<code class="wrap">{v.value}</code>{/if}
					{/snippet}
				</ResponsiveTable>{/if}
			{:else}
			<form novalidate onsubmit={save} data-hold={busy}>
				{#if rows.length === 0}
					<div class="unknown-note cardtext" data-testid="env-empty">
						<h3>No variables yet</h3>
						<p>Variables are the settings your app reads from its environment, such as <code>DATABASE_URL</code>. Mark passwords and tokens as secret: they are hidden after you save, and only revealed with a fresh code.</p>
						<p><a class="docs" href={ENV_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about environment variables (opens GitHub)</a></p>
					</div>
				{/if}
				{#if formError}<p class="error" id="env-form-error"><StatusIcon name="error" /> {formError}</p>{/if}
				<EnvEditor
					bind:rows
					bind:showTyped
					idp="env"
					caption="Environment variables of {ctx.ref}"
					{errors}
					{revealed}
					onreveal={reveal}
					onhide={hide}
					oncopy={copyValue}
					onedit={edited}
					{say}
					onfielderror={fieldError}
					onclearerror={clearError}
					onreplace={(r) => delete revealed[r.name]}
				>
					<button type="submit" id="env-save" class="primary" aria-disabled={busy || ctx.busy || nothingToSave ? 'true' : undefined} aria-describedby={nothingToSave ? 'env-why' : undefined}>{busy ? 'Saving…' : lost ? 'Save these variables' : 'Save variables'}</button>
					{#if conflictAt !== undefined}
						<button type="button" id="env-reload" onclick={reload}>Reload variables…</button>
						<button type="button" onclick={copyChanges}>Copy my changes (secrets not included)</button>
					{/if}
				</EnvEditor>
				{#if nothingToSave}<p id="env-why" class="hint">Nothing to save yet.</p>{/if}
				{#if conflictAt !== undefined}
					<p class="hint">Reload asks first, because it discards what you typed. Copy my changes copies the names and plain values you typed as text; typed secrets are left out of the copy and are lost on reload.</p>
				{/if}
			</form>
			{/if}
		{/if}
	</Card>
</div>

<ConfigFiles {ctx} />

<div class="stack">
	<Card id="env-ctx" title="Set by ServerDock" landmark={false}>
		<p class="hint">Read-only. These are added to every container after your variables, and cannot be changed or removed. Names starting with <code>SD_</code> are reserved.</p>
		<ResponsiveTable caption="Variables set by ServerDock" hideCaption columns={contextColumns} rows={contextRows} rowKey={(r: { name: string }) => r.name} rowLabel={(r: { name: string }) => r.name} empty="None.">
			{#snippet cell(r: { name: string; value: string; note?: string }, key: string)}
				{#if key === 'name'}<code>{r.name}</code>{:else if r.name === 'SD_ENV'}<code>{r.value}</code><span class="small">{r.note}</span>{:else}{r.value}{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>
</div>

<style>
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
	#env-form-error {
		margin: 0 0 0.75rem;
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
