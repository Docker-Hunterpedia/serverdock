<script lang="ts">
	// Settings > Backups > Storage (plan 0042, A): where backups are kept. Several targets, one default, and the one that takes
	// ServerDock's own state archives. What the server says about a target (a warning, a problem) is shown as it is.
	import { getContext, onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, giveUpAfter, runAction, unknownOutcome, withStepUp } from '../../../../../lib/api';
	import Card from '../../../../../lib/Card.svelte';
	import { copyText } from '../../../../../lib/copy';
	import { DATABASES_DOCS_URL } from '../../../../../lib/databases';
	import { focusStatus } from '../../../../../lib/focus';
	import FormDialog from '../../../../../lib/FormDialog.svelte';
	import type { MaintView } from '../../../../../lib/maintview.svelte';
	import { loadErrorMessage, notDone } from '../../../../../lib/services';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import TargetForm from '../../../../../lib/TargetForm.svelte';
	import { copiesWords, kindWord, nameOf, placeWords, type Target, type Targets } from '../../../../../lib/targets';

	const view = getContext<MaintView>('maint');
	const MAX = 8;
	let list: Targets | undefined = $state();
	let failedLoad = $state(false);
	/** undefined: no form; null: a new target; else the one being changed. */
	let editing: Target | null | undefined = $state();
	let busy = $state(false);
	let dialog: FormDialog | undefined = $state();
	let ctrl: AbortController | undefined;
	/** What a test on this visit said, by target and its last change: the server keeps no record of tests. */
	let tested: Record<string, string> = $state({});
	const testKey = (t: Target) => `${t.id}:${t.updated_at}`;

	/** A second action while one runs does nothing, so it is said, before any dialog or request. */
	async function blocked() {
		if (!busy) return false;
		view.say('');
		await tick();
		view.say('Another action is running. Try again when it ends.');
		return true;
	}

	async function load(): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<Targets>('backups.targets', {}, c.signal);
			if (c !== ctrl) return false;
			list = out;
			failedLoad = false;
			return true;
		} catch (e) {
			const msg = c === ctrl ? await loadErrorMessage(e) : undefined;
			if (msg === undefined) return false;
			failedLoad = true;
			await view.stop(msg);
			return false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	const targets = $derived(list?.targets ?? []);
	const archives = $derived(targets.find((t) => t.state_archives));

	/** The list and the tabs' marks, read again. Both are awaited: the marks' read clears the alert when it arrives. */
	async function reread() {
		const [, read] = await Promise.all([view.load(), load()]);
		return read;
	}

	async function open(t: Target | null) {
		view.say('');
		editing = undefined;
		await tick();
		editing = t;
	}
	async function closeForm() {
		const was = editing;
		editing = undefined;
		await tick();
		document.getElementById(was ? `edit-${was.id}` : 'add-target')?.focus();
	}

	/** One change to the list: asks for a code when the server wants one, then shows what it has now. */
	async function change(why: string, verb: string, run: () => Promise<string>) {
		if (await blocked()) return;
		busy = true;
		view.stepWhy = why;
		view.stepVerb = verb;
		view.say('Sending…');
		try {
			const done = await withStepUp(run);
			const read = await reread();
			view.say(read ? done : `${done} The list could not be read again: use Refresh.`);
			await focusStatus();
		} catch (e) {
			if (e instanceof Cancelled) {
				view.say('Cancelled. Nothing was changed.');
				return;
			}
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await view.fail(e, ''));
			await reread();
			await view.stop(e.code === 'network' ? unknownOutcome('look at the list before trying again') : notDone('Not changed: ', e));
		} finally {
			busy = false;
		}
	}

	const makeDefault = (t: Target) =>
		change(`to make ${nameOf(t)} the default`, 'Make default', async () => {
			await runAction('backups.target_default', { id: t.id! }, giveUpAfter(30_000));
			return `${nameOf(t)} is now the default. Databases that follow the default send their next backup there; their earlier copies stay at the old place and are not cleaned up by themselves.`;
		});
	const useForArchives = (t: Target | undefined) =>
		change(t ? `to copy state archives to ${nameOf(t)}` : 'to stop copying state archives', 'Save', async () => {
			await runAction('backups.target_default', { id: t?.id ?? 0, state_archives: true }, giveUpAfter(30_000));
			return t ? `State archives are now copied to ${nameOf(t)}.` : 'State archives are no longer copied to a target. They stay on this server.';
		});

	async function test(t: Target) {
		if (await blocked()) return;
		busy = true;
		view.say(`Testing ${nameOf(t)}…`);
		delete tested[testKey(t)]; // an earlier result is not the result of this test
		try {
			const out = await runAction<{ ok: boolean; message: string }>('backups.target_test', { id: t.id }, giveUpAfter(60_000));
			tested[testKey(t)] = out.ok ? 'The last test on this visit passed.' : 'The last test on this visit failed.';
			if (out.ok) {
				view.say(`${nameOf(t)}: ${out.message}`);
				await focusStatus();
			} else await view.stop(`${nameOf(t)}: ${out.message}`);
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			await view.stop(e.code === 'network' ? 'Could not reach the server: the result of the test is not known. Try again.' : e.message);
		} finally {
			busy = false;
		}
	}

	async function remove(t: Target) {
		if (await blocked()) return;
		const name = t.name!;
		const n = t.copies ?? 0;
		const r = await dialog?.ask({
			title: `Remove the target ${name}?`,
			lines: [
				n ? `${copiesWords(n)} kept there can no longer be restored from ServerDock. No copy is deleted: they stay where they are.` : 'No copies are kept there.',
				'Its saved credentials are forgotten. Your next step is a fresh authenticator code.'
			],
			label: `Type ${name} to confirm`,
			value: '',
			confirm: 'Remove target',
			match: name,
			invalid: `Type ${name} exactly as shown, then choose Remove target.`,
			danger: true
		});
		if (!r?.ok) return view.say('Cancelled. Nothing was removed.');
		await change(`to remove ${name}`, 'Remove target', async () => {
			const out = await runAction<{ unreachable: number }>('backups.target_remove', { id: t.id!, name }, giveUpAfter(30_000), name);
			if (editing?.id === t.id) editing = undefined;
			return `Removed ${name}.${out.unreachable ? ` ${copiesWords(out.unreachable)} there can no longer be restored from ServerDock.` : ''}`;
		});
	}

	async function copy(t: Target) {
		view.say((await copyText(t.public_key!)) ? 'Public key copied.' : 'Could not copy. Select the key and copy it yourself.');
	}
</script>

<div class="stack">
	<Card id="targets" title="Backup targets" testid="targets">
		<p>Backups are compressed, encrypted on this server with a key sealed by the master key, sent to a target, then read back and checked. Keep a copy of the master key off this server: without it no backup can be opened. <a href={DATABASES_DOCS_URL}>How backups work</a></p>
		{#if list?.waiting}<p class="unknown-note">{list.waiting}</p>{/if}
		{#if !list}
			<p class="note">{failedLoad ? '◌ Unknown: the targets could not be read. Reload the page to try again.' : 'Reading the targets…'}</p>
		{:else if !targets.length}
			<p>No target yet, so databases are not backed up.</p>
		{:else}
			<p class="long">ServerDock's own state archives: {archives ? `copied to ${nameOf(archives)} when copies off this server are on.` : 'not copied to any target.'}</p>
			<ul class="targets" role="list">
				{#each targets as t (t.id)}
					<li data-testid="target">
						<h3>{nameOf(t)}</h3>
						<p class="small">{kindWord(t.kind)}{t.default ? ' · default' : ''}{t.state_archives ? ' · takes the state archives' : ''} · {copiesWords(t.copies)}</p>
						<p class="long">{placeWords(t)}</p>
						{#if t.warning}<p class="warn"><StatusIcon name="warn" /> {t.warning}</p>{/if}
						{#if t.problem}<p class="problem"><StatusIcon name="error" /> Cannot be used now: {t.problem}</p>{/if}
						<p class="small">{tested[testKey(t)] ?? 'Not tested on this visit.'}</p>
						{#if t.kind === 'sftp'}
							<p class="long small">Pinned host key: <code>{t.fingerprint}</code></p>
							{#if t.public_key}
								<p class="small">Add this line to <code>authorized_keys</code> on the server. It allows file transfer only.</p>
								<div class="codeblock"><code>{t.public_key}</code><button type="button" onclick={() => copy(t)}>Copy public key<span class="sr"> of {nameOf(t)}</span></button></div>
							{/if}
						{/if}
						<div class="actions">
							<button type="button" onclick={() => test(t)} aria-disabled={busy ? 'true' : undefined}>Test<span class="sr"> {nameOf(t)}</span></button>
							<button type="button" id="edit-{t.id}" onclick={() => open(t)}>Change<span class="sr"> {nameOf(t)}</span></button>
							{#if !t.default}<button type="button" onclick={() => makeDefault(t)}>Make default<span class="sr"> target {nameOf(t)}</span></button>{/if}
							{#if t.state_archives}<button type="button" onclick={() => useForArchives(undefined)}>Stop copying state archives here</button>
							{:else if t.kind !== 'local'}<button type="button" onclick={() => useForArchives(t)}>Copy state archives here<span class="sr"> target {nameOf(t)}</span></button>{/if}
							<button type="button" onclick={() => remove(t)}>Remove<span class="sr"> {nameOf(t)}</span></button>
						</div>
					</li>
				{/each}
			</ul>
		{/if}
		{#if list && !list.waiting}
			{#if targets.length < MAX}<div class="actions"><button type="button" id="add-target" onclick={() => open(null)}>Add a target</button></div>
			{:else}<p class="small">There are {MAX} targets, which is the most.</p>{/if}
		{/if}
	</Card>

	{#if list && editing !== undefined}
		<div class="panel targetform">
			{#key editing}<TargetForm {view} edit={editing ?? undefined} {list} onsaved={reread} onclose={closeForm} />{/key}
		</div>
	{/if}
</div>

<FormDialog bind:this={dialog} />

<style>
	/* names, paths and fingerprints have nowhere to break */
	.targetform {
		padding: 1rem 1.25rem 1.125rem;
		overflow-wrap: anywhere;
	}
	.targetform :global(h2) {
		margin-top: 0;
		font-size: 0.9375rem;
	}
	.targets {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.targets li {
		padding: 1rem 0;
		border-top: 1px solid var(--line);
	}
	.targets h3 {
		margin: 0;
		font-size: 1rem;
		overflow-wrap: anywhere;
	}
	.long {
		overflow-wrap: anywhere;
	}
	.warn,
	.problem {
		font-weight: 600;
		overflow-wrap: anywhere;
	}
</style>
