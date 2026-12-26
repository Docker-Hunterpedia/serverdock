<script lang="ts">
	// Service > Environment, the config files (plan 0038 E). Read once with the page; every save sends the whole list and the version it
	// was made from. A secret file's text is in the page only while its dialog is open, and only after a fresh code or while it is typed.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp, type ActionInput } from './api';
	import { can } from './me.svelte';
	const may = can('services.files_set');
	import type { components } from './api-types';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { loadErrorMessage, notDone } from './services';
	import type { ServiceCtx } from './servicectx.svelte';

	type Files = components['schemas']['ServicesFilesGetOutput'];
	type File = Files['files'][number];
	let { ctx }: { ctx: ServiceCtx } = $props();
	const MODES = { '0444': 'Everyone in the container reads it', '0440': 'The app’s user and group read it', '0400': 'Only the app’s user reads it', '0644': 'Everyone reads it, the app’s user writes', '0640': 'The group reads it, the app’s user writes', '0600': 'Only the app’s user reads and writes' };

	let data: Files | undefined = $state();
	let loadError = $state('');
	let confirmDialog: ConfirmDialog | undefined = $state();
	let dialog: Dialog | undefined = $state();
	/** The file being edited; none for a new one. */
	let old: File | undefined = $state();
	let path = $state('');
	let content = $state('');
	let mode = $state('0444');
	let secret = $state(false);
	/** The saved text of the secret file is in the field (it was revealed). */
	let shown = $state(false);
	let error = $state('');
	let bad: '' | 'path' | 'content' = $state('');
	const kept = $derived(!!old?.secret && !shown);
	const ctrl = new AbortController();
	const wipe = () => {
		content = '';
	};

	async function load() {
		try {
			data = await runAction<Files>('services.files_get', { service: ctx.ref }, ctrl.signal);
			loadError = '';
		} catch (e) {
			loadError = (await loadErrorMessage(e)) ?? '';
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl.abort());

	function open(f?: File, text?: string) {
		old = f;
		path = f?.path ?? '';
		content = text ?? f?.content ?? '';
		mode = f?.mode ?? '0444';
		secret = !!f?.secret;
		shown = text !== undefined;
		error = bad = '';
		dialog?.open();
	}
	async function reveal(f: File) {
		try {
			const out = await withStepUp(() => runAction<{ content: string }>('services.file_reveal', { service: ctx.ref, path: f.path }), `to show ${f.path}`);
			// Another file was opened meanwhile: what is being edited stays.
			if (!ctrl.signal.aborted && !dialog?.opened()) open(f, out.content);
		} catch (e) {
			if (e instanceof Cancelled) ctx.say('Cancelled. Nothing was shown.');
			else await ctx.fail(e);
		}
	}

	async function complain(text: string, field: typeof bad = '') {
		error = text;
		bad = field;
		await tick();
		document.getElementById(`file-${field || 'error'}`)?.focus();
	}
	/** Saves the list with `next` in the place of `gone`. The error stays in the dialog when it is open. */
	async function put(gone: string | undefined, next: ActionInput<'services.files_set'>['files'][number] | undefined, done: string) {
		const end = ctx.begin('Saving…');
		if (!end) return false;
		const files = data!.files.filter((f) => f.path !== gone).map((f) => ({ path: f.path, mode: f.mode, secret: f.secret, ...(f.secret ? { keep: true } : { content: f.content ?? '' }) }));
		try {
			const out = await withStepUp(() => runAction<{ version: number; applied: boolean }>('services.files_set', { service: ctx.ref, base_version: data!.version, files: next ? [...files, next] : files }), 'to change the config files of an app that uses folders of the server', 'Save');
			dialog?.close();
			await Promise.all([load(), ctx.load(false)]);
			ctx.say(`${done} ${out.applied ? 'The live deploy already runs with these files.' : 'Deploy to apply.'}`);
			return true;
		} catch (e) {
			if (!(e instanceof ApiError) || e.status === 401) await ctx.fail(e);
			if (!(e instanceof ApiError) || e.status === 401) return false;
			const was = data!.version;
			if (e.status === 409) await load();
			const editing = dialog?.opened();
			const text = e.code === 'network' || data!.version === was ? notDone('Not saved: ', e) : `Not saved: somebody else changed the files. ${editing ? 'Saving again replaces their version of this file. To see it first, copy your text, then close this.' : 'The list is up to date now. Check it, then try again.'}`;
			if (!editing) {
				await ctx.alert(text);
				return false;
			}
			ctx.clearMessages();
			await complain(text);
			return false;
		} finally {
			end();
		}
	}
	async function save(e: SubmitEvent) {
		e.preventDefault();
		const p = path.trim();
		if (!p.startsWith('/')) return complain('Enter the full path, starting with /.', 'path');
		if (!old && data!.files.some((f) => f.path === p)) return complain('This file is already in the list. Edit it there.', 'path');
		const keep = kept && !content;
		if (keep && !secret) return complain('Enter the text: the saved text of a secret file is not made readable.', 'content');
		await put(old?.path, { path: p, mode, secret, ...(keep ? { keep } : { content }) }, `${p} is saved.`);
	}
	async function remove(f: File) {
		if (!(await confirmDialog?.ask({ title: `Remove ${f.path}?`, lines: ['The next deploy starts the app without it.', ...(f.secret ? ['Its text cannot be shown again after this.'] : [])], confirm: 'Remove file', danger: true }))) return;
		if (await put(f.path, undefined, `${f.path} is removed.`)) document.getElementById('files-title')?.focus();
	}
</script>

<svelte:window onpagehide={wipe} />
<ConfirmDialog bind:this={confirmDialog} />

<Card id="files" title="Config files" landmark={false} subpage>
	{#snippet actions()}{#if data && may}<button type="button" onclick={() => open()}>Add file</button>{/if}{/snippet}
	{#if loadError}
		<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the config files. {loadError} <button type="button" onclick={load}>Try again</button></p>
	{:else if !data}
		<p class="note">Loading the config files…</p>
	{:else}
		{#if data.lost}<p data-testid="files-lost"><StatusIcon name="error" /> <strong>The saved config files are lost</strong> with the key that sealed them. Deploys are refused until you add them again. Add every file the app needs before you deploy.</p>{/if}
		{#if !may}<p class="hint">Changing the files, and showing a secret one, needs an administrator.</p>{/if}
		<p class="hint">Text files ServerDock writes into the container before the app starts, such as a config.yml.{data.version && !data.applied ? ' The live deploy does not run with this list yet: deploy to apply it.' : ''}</p>
		{#if data.files.length}
			<ul class="rows act" role="list">
				{#each data.files as f (f.path)}
					<li>
						<span><code>{f.path}</code><span class="small">{f.secret ? 'Secret, ' : ''}{f.size.toLocaleString('en-US')} bytes. {MODES[f.mode as keyof typeof MODES] ?? f.mode}</span></span>
						{#if may}<span class="acts">
							{#if f.secret}<button type="button" onclick={() => reveal(f)}>Reveal<span class="sr"> {f.path}</span></button>{/if}
							<button type="button" onclick={() => open(f)}>Edit<span class="sr"> {f.path}</span></button>
							<button type="button" onclick={() => remove(f)}>Remove<span class="sr"> {f.path}</span></button>
						</span>{/if}
					</li>
				{/each}
			</ul>
		{/if}
	{/if}
</Card>

<Dialog bind:this={dialog} title={old ? `Edit ${old.path}` : 'Add a config file'} wide onclose={wipe}>
	<form novalidate onsubmit={save}>
		{#if error && !bad}<p id="file-error" class="error" role="alert" tabindex="-1">{error}</p>{/if}
		{#if !old}<Field id="file-path" label="Path in the container" bind:value={path} maxlength={255} autocomplete="off" hint="For example /etc/app/config.yml. Not inside a volume or a bind mount." error={bad === 'path' ? error : undefined} />{/if}
		<label class="chk"><input type="checkbox" bind:checked={secret} aria-describedby="file-secret-hint" /> Secret</label>
		<p id="file-secret-hint" class="hint">Its text is hidden after you save, and shown only with a fresh code.</p>
		<div class="field">
			<label for="file-mode">Who can read it</label>
			<select id="file-mode" bind:value={mode}>{#each Object.entries(MODES) as [m, text] (m)}<option value={m}>{text} ({m})</option>{/each}</select>
		</div>
		<!-- Last, so that on a phone the pinned buttons never lie over a small control while the text has the focus. -->
		<div class="field">
			<label for="file-content">Text</label>
			<textarea id="file-content" rows="10" bind:value={content} spellcheck="false" autocomplete="off" autocapitalize="none" aria-invalid={bad === 'content' ? 'true' : undefined} aria-describedby="file-content-hint{bad === 'content' ? ' file-content-error' : ''}"></textarea>
			<p id="file-content-hint" class="hint">{kept ? 'The saved text is hidden. Leave this empty to keep it, or type the new text.' : 'At most 32 KiB, and 48 KiB for all files together; less when the text has very many quotes, line breaks or backslashes.'}</p>
			{#if bad === 'content'}<p id="file-content-error" class="error">{error}</p>{/if}
		</div>
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>Save file</button>
			<button type="button" onclick={() => dialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<style>
	/* A long path keeps its own line on a phone, and the buttons go under it. */
	ul.rows > li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
	}
	li > span:first-child {
		flex: 1 1 12rem;
		min-width: 0;
	}
	textarea {
		display: block;
		width: 100%;
		padding: 0.5rem 0.75rem;
		font: 0.875rem/1.5 var(--mono);
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5rem;
	}
	textarea[aria-invalid='true'] {
		border: 2px solid var(--red);
	}
	select {
		max-width: 100%;
	}
</style>
