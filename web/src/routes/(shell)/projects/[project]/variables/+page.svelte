<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	import Icon from '../../../../../lib/Icon.svelte';
	import MoreMenu from '../../../../../lib/MoreMenu.svelte';
	import { screen } from '../../../../../lib/screen.svelte';
	import { warningSentence } from '../../../../../lib/pushcheck';
	// The shared variables of a project (plan 0051 D4, D11). Names and users are read with the page; a value only after
	// a one-time code, one set at a time, and it is forgotten when the page is left or unloaded.
	import { onDestroy, tick, untrack } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import MenuButton, { type MenuEntry } from '../../../../../lib/MenuButton.svelte';
	import OtpInput from '../../../../../lib/OtpInput.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import type { components } from '../../../../../lib/api-types';
	import { ApiError, runAction } from '../../../../../lib/api';
	import { envChanges, envLines, type Pair } from '../../../../../lib/sharedtext';
	import { isAdmin } from '../../../../../lib/me.svelte';
	import { getProject } from '../../../../../lib/project.svelte';
	import { wantedStopped } from '../../../../../lib/power';
	import { loadErrorMessage, mutationMessage } from '../../../../../lib/services';

	type Sets = components['schemas']['ProjectsVariablesOutput'];
	type Scope = 'project' | 'environment';
	type Variable = Sets['scopes'][number]['variables'][number];
	const ctx = getProject();
	const environment = $derived(ctx.ref?.environment || 'production');

	let sets: Sets | undefined = $state.raw();
	let shown: Partial<Record<Scope, { version: number; vars: Pair[] }>> = $state.raw({});
	let status = $state('');
	let error = $state('');
	let busy = $state(false);

	async function read() {
		try {
			sets = await runAction<Sets>('projects.variables', { project: ctx.project });
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = `The variables could not be loaded: ${msg}`;
		}
	}
	// Forgotten on pagehide too: the page may be kept by the browser.
	const forget = () => (shown = {});
	$effect(() => {
		void ctx.project;
		untrack(() => {
			shown = {};
			void read();
		});
	});
	onDestroy(() => (shown = {}));

	const of = (s: Scope) => sets?.scopes.find((x) => x.scope === s);
	const ref = (s: Scope, name: string) => `\${{${s}.${name}}}`;
	async function said(message: string) {
		[status, error] = [message, ''];
		await tick();
		if (message) document.getElementById('vars-said')?.focus();
	}
	async function refused(e: unknown) {
		if (!(e instanceof ApiError)) throw e;
		if ((await loadErrorMessage(e)) === undefined) return '';
		return mutationMessage(e);
	}

	// ---- saving ------------------------------------------------------------
	async function send(s: Scope, base: number, set: Pair[], remove: string[]) {
		await runAction('projects.variables_set', { project: ctx.project, scope: s, base_version: base, ...(set.length ? { set } : {}), ...(remove.length ? { remove } : {}) });
		// What was shown is out of date.
		shown = { ...shown, [s]: undefined };
		await read();
	}

	let editDialog: Dialog | undefined = $state();
	let scope: Scope = $state('environment');
	let editing = $state('');
	let name = $state('');
	let value = $state('');
	let formError = $state('');
	/** What the server refused, when it is not about the name. */
	let formRefused = $state('');
	/** The version the form was opened on: a change made meanwhile is refused, not overwritten. */
	let base = 0;
	function edit(s: Scope, v = '') {
		[scope, editing, name, value, formError, formRefused] = [s, v, v, '', '', ''];
		base = of(s)?.version ?? 0;
		editDialog?.open();
	}
	/** Focus, also when the field already has it (Enter was pressed there): only a new focus reads the error. */
	function toField(id: string) {
		const el = document.getElementById(id);
		if (el && el === document.activeElement) el.blur();
		el?.focus();
	}
	/** A problem with the name: the field takes the focus, so its description is read. */
	async function nameProblem(message: string) {
		formError = message;
		await tick();
		toField('v-name');
	}
	const short = (v: string) => v.length > 0 && new TextEncoder().encode(v).length < 8;
	async function save(e: SubmitEvent) {
		e.preventDefault();
		const n = name.trim();
		if (!/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(n)) return void nameProblem('Use letters, digits and underscores, not starting with a digit.');
		if (!editing && of(scope)?.variables.some((v) => v.name === n)) return void nameProblem(`${n} is already there.`);
		if (editing && value === '') return void editDialog?.close();
		if (busy) return;
		busy = true;
		[formError, formRefused] = ['', ''];
		try {
			await send(scope, editing ? base : (of(scope)?.version ?? 0), [{ name: n, value }], []);
			editDialog?.close();
			value = '';
			await said(`${n} saved. Services get it when they are deployed.`);
		} catch (err) {
			formRefused = await refused(err);
			// Changed meanwhile: read again, so that saving once more does not ask for the form to be typed again.
			if (err instanceof ApiError && err.status === 409) {
				await read();
				base = of(scope)?.version ?? 0;
			}
		} finally {
			busy = false;
		}
	}

	let confirmDialog: ConfirmDialog | undefined = $state();
	async function remove(s: Scope, v: Variable) {
		const at = of(s)?.version ?? 0;
		const users = v.used_by.length ? `These services use it, and their next deploy fails until you change them: ${v.used_by.join(', ')}.` : 'No service uses it.';
		if (!(await confirmDialog?.ask({ title: `Delete ${v.name}?`, lines: [users], confirm: `Delete ${v.name}` }))) return;
		try {
			await send(s, at, [], [v.name]);
			await said(`${v.name} deleted.`);
		} catch (e) {
			error = await refused(e);
		}
	}
	async function copy(s: Scope, n: string) {
		try {
			await navigator.clipboard.writeText(ref(s, n));
			await said(`Copied ${ref(s, n)}.`);
		} catch {
			await said(`The reference is ${ref(s, n)}. The browser did not let it be copied.`);
		}
	}

	// ---- values ------------------------------------------------------------
	let codeDialog: Dialog | undefined = $state();
	let code = $state('');
	let codeError = $state('');
	let after: ((s: Scope) => void) | undefined;
	/** Counts the code dialogs: an answer for one that was closed is dropped. */
	let asking = 0;
	function withCode(s: Scope, then?: (s: Scope) => void) {
		if (shown[s]) return then?.(s);
		[scope, code, codeError, after] = [s, '', '', then];
		codeDialog?.open();
	}
	async function reveal(e: SubmitEvent) {
		e.preventDefault();
		if (code.length !== 6) {
			codeError = 'Enter the 6 digits from your authenticator app.';
			await tick();
			return void toField('var-code');
		}
		if (busy) return;
		busy = true;
		// The set asked for, and whether its dialog was closed while the answer was on its way.
		const [asked, then, at] = [scope, after, ++asking];
		try {
			const out = await runAction<{ version: number; variables: Pair[] }>('projects.variables_reveal', { project: ctx.project, scope: asked, code });
			if (at !== asking) return;
			shown = { ...shown, [asked]: { version: out.version, vars: out.variables } };
			codeDialog?.close();
			then?.(asked);
		} catch (err) {
			if (at !== asking) return;
			code = '';
			codeError = await refused(err);
			await tick();
			toField('var-code');
		} finally {
			busy = false;
		}
	}
	const valueOf = (s: Scope, n: string) => shown[s]?.vars.find((v) => v.name === n)?.value;

	let textDialog: Dialog | undefined = $state();
	let text = $state('');
	let textError = $state('');
	function openText(s: Scope) {
		[scope, textError, text] = [s, '', envLines(shown[s]?.vars ?? [])];
		opened = text;
		textDialog?.open();
	}
	/** A set with nothing in it has no value to protect, so no code is asked for. */
	function asText(s: Scope) {
		if (!of(s)?.variables.length) {
			[scope, textError, text, opened] = [s, '', '', ''];
			return textDialog?.open();
		}
		withCode(s, openText);
	}
	/** The text as the dialog opened it, to know whether Escape would lose something. */
	let opened = $state('');
	async function escapeText() {
		if (await confirmDialog?.ask({ title: 'Close and lose what you typed?', lines: ['It is not saved.'], confirm: 'Close', danger: true })) textDialog?.close();
	}
	async function saveText(e: SubmitEvent) {
		e.preventDefault();
		const from = shown[scope];
		const out = envChanges(from?.vars ?? [], text);
		if ('problem' in out) return void (textError = out.problem);
		if (!out.set.length && !out.remove.length) return void textDialog?.close();
		if (busy) return;
		busy = true;
		try {
			await send(scope, from?.version ?? of(scope)?.version ?? 0, out.set, out.remove);
			textDialog?.close();
			text = '';
			await said('Variables saved. Services get them when they are deployed.');
		} catch (err) {
			textError = await refused(err);
		} finally {
			busy = false;
		}
	}

	// ---- services that run older values --------------------------------------
	const stale = $derived(sets?.stale ?? []);
	// Only the services of this environment are deployed from this page: the others are named, with their page.
	const project = (ref: string) => ref.slice(0, ref.indexOf('/'));
	const here = $derived(stale.filter((s) => project(s.service) === ctx.project));
	const elsewhere = $derived(stale.filter((s) => project(s.service) !== ctx.project));
	// A service that is wanted stopped is left alone: a deploy would start it.
	const stopped = $derived(new Set(ctx.list.filter((s) => wantedStopped(s)).map((s) => s.service)));
	const uploaded = (ref: string) => !ctx.list.find((s) => s.service === ref)?.git;
	const skipped = $derived(here.filter((s) => stopped.has(s.service) || (s.build_again && uploaded(s.service))));
	const todo = $derived(here.filter((s) => !skipped.includes(s)));
	const app = (ref: string) => ref.slice(ref.indexOf('/') + 1);
	const listed = (refs: string[]) => refs.map(app).join(', ');
	async function deployStale() {
		if (busy) return;
		const wanted = todo;
		const lines = [`Deploys ${listed(wanted.map((s) => s.service))} with the current values. It runs in the background.`];
		const built = wanted.filter((s) => s.build_again).map((s) => s.service);
		if (built.length) lines.push(`${listed(built)} is built again from the newest commit, because a value is part of the build.`);
		// A warning about a repository is said wherever a build of it is asked for (plan 0066).
		for (const ref of built) {
			const check = ctx.list.find((s) => s.service === ref)?.push_check;
			if (check?.warning) lines.push(`${app(ref)}: ${warningSentence(check)}`);
		}
		if (!(await confirmDialog?.ask({ title: `Deploy ${wanted.length} ${wanted.length === 1 ? 'service' : 'services'}?`, lines, confirm: 'Deploy' }))) return;
		busy = true;
		[error, status] = ['', 'Sending the deploy requests…'];
		const queued: string[] = [];
		const failed: string[] = [];
		for (const s of wanted) {
			try {
				await runAction(s.build_again ? 'builds.start' : 'services.deploy', { service: s.service });
				queued.push(s.service);
			} catch (e) {
				failed.push(`${app(s.service)}: ${await refused(e)}`);
			}
		}
		await Promise.all([ctx.load(), read()]);
		busy = false;
		await said(queued.length ? `Queued for ${listed(queued)}. Not live yet.` : '');
		if (failed.length) error = `Not queued. ${failed.join(' ')}`;
	}

	const columns = [
		{ key: 'name', label: 'Name' },
		{ key: 'value', label: 'Value', phone: 'detail' },
		{ key: 'used', label: 'Used by', phone: 'row' },
		{ key: 'more', label: 'Actions', phone: 'action' }
	];
	function menu(s: Scope, v: Variable): MenuEntry[] {
		const copyEntry: MenuEntry = { label: 'Copy reference', onpick: () => void copy(s, v.name) };
		if (!isAdmin()) return [copyEntry];
		return [{ label: 'Change value', onpick: () => edit(s, v.name) }, copyEntry, 'separator', { label: 'Delete', danger: true, onpick: () => void remove(s, v) }];
	}
</script>

{#if error}<p class="note" role="alert">{error}</p>{/if}
<p class="note" id="vars-said" role="status" tabindex="-1">{status}</p>

{#if sets}
	{#if here.length}
		<div class="apply">
			<p><StatusIcon name="warn" /> <span><b>{listed(here.map((s) => s.service))} {here.length === 1 ? 'runs' : 'run'} with older values.</b> A service gets changes when it is deployed.
				{#each skipped as s (s.service)}{' '}{app(s.service)} {stopped.has(s.service) ? 'is stopped and is not deployed here.' : 'has a value in its build: run serverdock up in its folder again.'}{/each}</span></p>
			{#if todo.length}<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={deployStale}>Deploy {todo.length} {todo.length === 1 ? 'service' : 'services'}</button>{/if}
		</div>
	{/if}

	{#if elsewhere.length}
		<div class="apply">
			<p><StatusIcon name="warn" /> <span>Other environments run older values too and are not deployed from here:
				{#each elsewhere as s (s.service)}{' '}<a href="/projects/{encodeURIComponent(project(s.service))}/variables">{s.service}</a>{/each}</span></p>
		</div>
	{/if}

	{#each [['project', 'Project variables', 'Shared by the services of every environment.'], ['environment', `Environment variables: ${environment}`, `Only for ${environment}.`]] as const as [s, title, explain] (s)}
		<div class="vars">
			<Card id="vars-{s}" {title}>
				{#snippet actions()}
					{#if isAdmin()}
						{#if of(s)?.variables.length}<button type="button" class={{ 'icon-only': !screen.wide }} title={screen.wide ? undefined : shown[s] ? 'Hide values' : 'Reveal values'} onclick={() => (shown[s] ? (shown = { ...shown, [s]: undefined }) : withCode(s))}>{#if !screen.wide}<Icon name={shown[s] ? 'eyeoff' : 'eye'} />{/if}<span class={{ sr: !screen.wide }}>{shown[s] ? 'Hide values' : 'Reveal values'}</span><span class="sr"> of {s} variables</span></button>{/if}
						{#if screen.wide || s === 'project'}<button type="button" onclick={() => asText(s)}>Edit as .env<span class="sr">, {s} variables</span></button>{/if}
						{#if s === 'environment'}<button type="button" class="primary" onclick={() => edit('environment')}>Add variable</button>{/if}
						{#if !screen.wide && s === 'environment'}<MoreMenu label="More for the environment variables" items={[{ label: 'Edit as .env', icon: 'services', onpick: () => asText(s) }]} />{/if}
					{/if}
				{/snippet}
				<p class="note">{explain} Write <code>{ref(s, 'NAME')}</code> in a service’s variable to use one.</p>
				{#if s === 'project' && !stale.length && sets.scopes.some((x) => x.variables.length)}
					<p class="note"><StatusIcon name="ok" /> All services run with the current values.</p>
				{/if}
				<ResponsiveTable caption={title} hideCaption {columns} rows={of(s)?.variables ?? []} rowKey={(v) => v.name} rowLabel={(v) => v.name} empty="No variables yet.">
					{#snippet phone(v: Variable)}
						{const shownValue = $derived(valueOf(s, v.name))}
						<Line about="for {v.name}" menu={menu(s, v)} facts={[v.used_by.length ? `used by ${listed(v.used_by)}` : 'no service uses it']}>
							{#snippet name()}<code>{v.name}</code>{/snippet}
							{#snippet note()}{#if shownValue !== undefined}<code>{shownValue}</code>{:else}<span aria-hidden="true">••••••••</span><span class="sr">Hidden</span>{/if}{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(v: Variable, key: string)}
						{#if key === 'name'}<code class="brk">{v.name}</code>
						{:else if key === 'value'}{const shownValue = $derived(valueOf(s, v.name))}{#if shownValue !== undefined}<code class="brk">{shownValue}</code>{:else}<span aria-hidden="true" class="hidden">••••••••</span><span class="sr">Hidden</span>{/if}
						{:else if key === 'used'}{v.used_by.length ? listed(v.used_by) : 'No service'}
						{:else}<MenuButton label="Actions for {v.name}" compact items={menu(s, v)} />{/if}
					{/snippet}
				</ResponsiveTable>
			</Card>
		</div>
	{/each}
{:else if !error}
	<p class="note">Loading the variables…</p>
{/if}

<svelte:window onpagehide={forget} />

<ConfirmDialog bind:this={confirmDialog} />

<Dialog bind:this={codeDialog} title="Show the values?" onclose={() => ((code = ''), asking++)}>
	<form onsubmit={reveal} novalidate>
		<p>The values of the {scope} variables are shown on this page until you hide them or leave.</p>
		<OtpInput id="var-code" label="6-digit code" bind:value={code} invalid={!!codeError} describedby="var-code-msg" />
		<p id="var-code-msg" class={codeError ? 'error' : 'hint'}>{codeError || 'From your authenticator app.'}</p>
		<div class="actions"><button type="button" onclick={() => codeDialog?.close()}>Cancel</button><button type="submit" class="primary">Show values</button></div>
	</form>
</Dialog>

<Dialog bind:this={editDialog} title={editing ? `Change ${editing}` : 'Add variable'} onclose={() => (value = '')}>
	<form onsubmit={save} novalidate>
		{#if !editing}
			<div class="field">
				<label for="v-scope">Where</label>
				<select id="v-scope" bind:value={scope}>
					<option value="environment">This environment: {environment}</option>
					<option value="project">The whole project</option>
				</select>
			</div>
		{/if}
		<Field id="v-name" label="Name" bind:value={name} error={formError} readonly={!!editing} />
		<Field id="v-value" label="Value" type="password" bind:value noManager hint={editing ? 'Leave empty to keep the value.' : 'Kept encrypted and hidden.'} describedby="v-short" />
		<p class="hint" id="v-short" role="status">{short(value) ? 'A value under 8 characters is not hidden in logs.' : ''}</p>
		<p class="error" role="alert">{formRefused}</p>
		<div class="actions"><button type="button" onclick={() => editDialog?.close()}>Cancel</button><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save variable</button></div>
	</form>
</Dialog>

<Dialog bind:this={textDialog} title="Edit {scope} variables" wide dismissable={text === opened} onrefuse={escapeText} onclose={() => (text = '')}>
	<form onsubmit={saveText} novalidate>
		<div class="field">
			<label for="v-env">One NAME=value per line</label>
			<textarea id="v-env" rows="10" spellcheck="false" bind:value={text} aria-invalid={textError ? 'true' : undefined} aria-describedby="v-env-hint v-env-error"></textarea>
			<p class="hint" id="v-env-hint">A line that is removed deletes its variable. A value under 8 characters is not hidden in logs.</p>
			<p class="error" id="v-env-error" role="alert">{textError}</p>
		</div>
		<div class="actions"><button type="button" onclick={() => textDialog?.close()}>Cancel</button><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save variables</button></div>
	</form>
</Dialog>

<style>
	.apply {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem 1.5rem;
		margin-bottom: 1.125rem;
		padding: 0.75rem 1rem;
		border: 1px solid var(--amber);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.apply p {
		display: flex;
		gap: 0.625rem;
		margin: 0;
		flex: 1 1 18rem;
	}
	/* Not "card": that is the app's centred sign-in card. */
	.vars {
		margin-bottom: 1rem;
	}
	.hidden {
		color: var(--faint);
		letter-spacing: 0.1em;
	}
	.brk {
		overflow-wrap: anywhere;
		white-space: pre-wrap;
	}
	textarea {
		font-family: var(--mono);
	}
	.actions {
		justify-content: flex-end;
	}
	@media (max-width: 56.24rem) {
		:global(.panel-head:has(> h2[id^='vars-'])) {
			flex-wrap: wrap;
		}
		:global(.panel-head > h2[id^='vars-']) {
			flex: 1 0 9rem;
		}
	}
</style>
