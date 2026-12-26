<script lang="ts">
	// One adoption (plan 0044, D6). It goes on without this page: the page only reads it, again while ServerDock works,
	// and says each state once. Nothing here calls an app taken over before its state is "adopted".
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../../lib/api';
	import type { Adoption } from '../../../../lib/adopt';
	import { loadErrorMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import FormDialog, { type FormSpec } from '../../../../lib/FormDialog.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';

	const project = page.params.project!;
	let a: Adoption | undefined = $state();
	let none = $state(false);
	let readError = $state('');
	let actionError = $state('');
	let status = $state('');
	let busy = $state(false);
	let dialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let timer: ReturnType<typeof setTimeout> | undefined;
	let gone = false;
	let said = '';
	let why = '';
	let readAt = $state('');
	let stageEl: HTMLElement | undefined = $state();
	let wait = 2000; // between tries while nothing was read yet: doubled, up to half a minute

	async function load() {
		clearTimeout(timer);
		try {
			const out = await runAction<{ adoptions: Adoption[] }>('adopt.list', { project });
			if (gone) return;
			a = out.adoptions[0];
			none = !a;
			readError = '';
			readAt = absolute(new Date().toISOString());
			wait = 2000;
			// Each new stage or reason, once: a step's count changes only a few times in a run.
			const now = a ? [a.stage, a.reason].filter(Boolean).join('. ') : '';
			if (now !== said) {
				if (said) status = now;
				said = now;
			}
		} catch (e) {
			if (gone) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			readError = msg;
		}
		// Again while ServerDock works, and after a read that failed; not in a tab nobody sees.
		clearTimeout(timer);
		if (gone || document.hidden || !(readError || (a ? a.working : !none))) return;
		const working = !!a?.working;
		timer = setTimeout(load, working ? 2000 : wait);
		if (!working) wait = Math.min(wait * 2, 30_000);
	}
	const seen = () => (document.hidden ? clearTimeout(timer) : void load());
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(why, 'Confirm'));
		void load();
	});
	onDestroy(() => {
		gone = true;
		clearTimeout(timer);
		setStepUpHandler(undefined);
	});

	/** The typed name, then a fresh code, then the action. It answers the refusal, for a second question. */
	async function act(spec: Omit<FormSpec, 'label' | 'value' | 'match' | 'invalid' | 'confirmHint' | 'danger'>, action: 'adopt.go_back' | 'adopt.close', extra: { accept_gone?: boolean; state?: string }, done: string): Promise<ApiError | undefined> {
		const r = await dialog!.ask({ ...spec, label: `Type ${project} to confirm`, value: '', match: project, invalid: `Type ${project} exactly as shown.`, confirmHint: 'The button works once the name above matches exactly.', danger: true });
		if (!r.ok) {
			status = 'Cancelled. Nothing was changed.';
			return;
		}
		busy = true;
		actionError = '';
		status = '';
		why = `to confirm this for ${project}`;
		try {
			await withStepUp(() => runAction(action, { project, ...extra }, undefined, project));
			status = done;
		} catch (err) {
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was changed.';
				return;
			}
			// Whatever became of it, the page reads the state again before it says why.
			await reread();
			if (err instanceof ApiError) return err;
			actionError = 'That did not work.';
			return;
		} finally {
			busy = false;
		}
		await reread();
	}
	/** Reads again; when the button that had the focus is gone with the old state, the focus goes to the stage. */
	async function reread() {
		await load();
		await tick();
		if (document.activeElement === document.body) stageEl?.focus();
	}

	async function goBack() {
		if (busy || !a) return;
		const lines = [
			a.stopped_at ? `The old app continues with its data of ${absolute(a.stopped_at)}. What was written since then stays in the new volumes.` : 'The old containers were not stopped yet. What was made for the new app is removed.',
			'The new app’s containers are stopped and removed first.'
		];
		const refused = await act({ title: `Go back to the old app of ${project}?`, lines, confirm: 'Go back' }, 'adopt.go_back', {}, 'Going back.');
		if (!refused) return;
		if (!refused.message.includes('accept_gone')) return void (actionError = refused.message);
		const again = await act({ title: 'Go back although containers are gone?', lines: [refused.message.replace(/\. Send accept_gone.*$/, '.'), ...lines], confirm: 'Go back all the same' }, 'adopt.go_back', { accept_gone: true }, 'Going back.');
		if (again) actionError = again.message;
	}
	async function finish() {
		if (busy || !a) return;
		const shown = a.state; // the question asked, whatever the page reads meanwhile
		const spec =
			a.state === 'returned'
				? { title: `Close the case of ${project}?`, lines: ['The warning ends. Nothing is changed or deleted, and the new services stay held.'], confirm: 'I have dealt with it' }
				: a.state === 'attention'
					? { title: `Keep the new apps of ${project}?`, lines: ['The new apps become ordinary apps, and one may then start beside the old one. Delete what should not run.'], confirm: 'Keep the new apps' }
					: { title: `Finish the adoption of ${project}?`, lines: ['The record ends and nothing is deleted. You cannot go back from here afterwards. The old containers stay stopped and are yours to remove.'], confirm: 'Finish' };
		const refused = await act(spec, 'adopt.close', { state: shown }, 'Done.');
		if (refused) actionError = refused.message;
	}
	const can = (x: string) => a?.actions.includes(x);
</script>

<svelte:head>
	<title>Adoption of {project} · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/docker/containers">Docker</a></li><li><a href="/adopt">Adopt</a></li><li aria-current="page">{project}</li></ol></nav>
<div class="head">
	<div>
		<PageHeading>Adoption of {project}</PageHeading>
		{#if a}<p class="sub">From {a.source}, started {absolute(a.created_at)}</p>{/if}
	</div>
</div>

<svelte:document onvisibilitychange={seen} />

<Alerts error={[actionError, readError].filter(Boolean).join(' ')} {status} />

<div class="stack narrow">
	{#if none}
		<p>There is no adoption of this name.</p>
	{:else if !a}
		<p>{readError ? 'It could not be read. Trying again.' : 'Loading…'}</p>
	{:else}
		<Card id="state" title="State">
			<p data-testid="stage" tabindex="-1" bind:this={stageEl}><strong>{a.stage}</strong></p>
			{#if readError}<p>Last read at {readAt}; it may have changed since. Trying again.</p>{/if}
			{#if a.working}
				<p>You can leave this page: the work goes on without it. Come back from Docker, then Adopt running containers.</p>
			{:else if a.state === 'adopted'}
				<p>Adopted on {absolute(a.finished_at)}. The old containers are stopped and kept. Nobody outside reaches the new app until you add a domain or a public port.</p>
			{:else if a.state === 'attention'}
				<p>ServerDock could not finish or undo this by itself. Choose whether to go back to the old app or to keep the new apps. The commands that start the old app by hand are in this file on the server: <code>{a.by_hand_file}</code></p>
			{/if}
			{#if a.reason}<p>{a.state === 'returned' ? 'Why, and what was kept:' : 'Reason:'} {a.reason}</p>{/if}
			<div class="actions">
				{#if can('go_back')}<button type="button" onclick={goBack} aria-disabled={busy ? 'true' : undefined}>Go back to the old app…</button>{/if}
				{#if can('close')}<button type="button" onclick={finish} aria-disabled={busy ? 'true' : undefined}>{a.state === 'returned' ? 'I have dealt with it…' : a.state === 'attention' ? 'Keep the new apps…' : 'Finish…'}</button>{/if}
			</div>
		</Card>
		<Card id="apps" title="Apps">
			<ul class="plainlist" role="list">
				{#each a.services as s (s.container)}
					<li>
						Old container <code>{s.container}</code>{s.gone ? ' (gone)' : s.was_running ? '' : ' (was stopped)'}{#if s.service}: new app <a href="/services/{s.service}">{s.service}</a>{s.deployed ? '' : ', not deployed'}{/if}
						{#if a.state === 'adopted' && s.service}
							<span class="next"><a href="/services/{s.service}/domains/new">Add a domain<span class="sr"> to {s.service}</span></a> <a href="/services/{s.service}/settings">Public port<span class="sr"> of {s.service}</span></a></span>
						{/if}
					</li>
				{/each}
			</ul>
		</Card>
	{/if}
</div>

<FormDialog bind:this={dialog} />
<StepUpDialog bind:this={stepUp} />

<style>
	.next {
		display: flex;
		flex-wrap: wrap;
		gap: 0 1rem;
	}
	.next a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
</style>
