<script lang="ts">
	// Settings > Housekeeping (plan 0011 steps 3 and 4): disk cleanup with a preview, and the daily run's settings
	// (automatic cleanup, the "update available" check). Cleanup only ever removes images ServerDock pulled that no
	// live, queued, running or recent rollback version uses, and build cache unused for a day.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import FormDialog from '../../../../lib/FormDialog.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import SettingsNav from '../../../../lib/SettingsNav.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { loadErrorMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';
	import { shortImage, sizeText, type Cleanup, type CleanupImage, type Housekeeping } from '../../../../lib/observe';

	let preview: Cleanup | undefined = $state();
	let hk: Housekeeping | undefined = $state();
	let loadError: string | null = $state(null);
	let previewError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let busy = $state(false);
	let autoCleanup = $state(true);
	let updateCheck = $state(true);
	let ctrl: AbortController | undefined;

	async function loadPreview(c: AbortController) {
		try {
			preview = await runAction<Cleanup>('cleanup.preview', {}, c.signal);
			previewError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) previewError = msg;
		}
	}
	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			hk = await runAction<Housekeeping>('housekeeping.status', {}, c.signal);
			if (c !== ctrl) return;
			autoCleanup = hk.auto_cleanup;
			updateCheck = hk.update_check;
			loadError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
			return;
		}
		await loadPreview(c);
		if (announce && c === ctrl) status = preview ? `Updated. ${preview.summary}` : 'Updated.';
	}
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask('to clean up the disk', 'Clean up'));
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
		formDialog?.close();
	});

	async function failWith(err: unknown, what: string) {
		status = '';
		if (err instanceof Cancelled) {
			status = `Cancelled. ${what} was not done.`;
			return;
		}
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) {
			await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
			return;
		}
		alert = err.code === 'network' ? `Could not reach the server. ${what} may or may not have happened: use Refresh to check.` : `${what} failed: ${err.message}`;
		await tick();
		alerts?.focus();
	}

	async function cleanUp() {
		if (busy || !preview) return;
		if (preview.images.length === 0 && !(preview.build_cache_bytes > 0)) {
			status = 'Nothing to remove right now.';
			return;
		}
		const n = preview.images.length;
		const asked = await formDialog?.ask({
			title: 'Clean up the disk now?',
			lines: [
				`Removes ${n} old ${n === 1 ? 'image' : 'images'} (up to ${sizeText(preview.images_bytes)}) and the build cache unused for a day${preview.build_cache_known ? ` (${sizeText(preview.build_cache_bytes)})` : ''}.`,
				'Kept: every live version, anything queued or running, the newest 10 versions of each service that were live (for rollback), and every image ServerDock did not pull. An older version can still be rolled back to: its image is pulled again.',
				'This needs a fresh two-factor code.'
			],
			label: 'Type images to confirm',
			value: '',
			match: 'images',
			invalid: 'Type images exactly.',
			confirm: 'Clean up',
			danger: true
		});
		if (!asked?.ok) {
			status = 'Cancelled. Nothing was removed.';
			return;
		}
		busy = true;
		alert = null;
		status = 'Cleaning up…';
		try {
			const out = await withStepUp(() => runAction<Cleanup>('cleanup.run', {}, undefined, 'images'));
			status = `Done: ${out.summary}`;
			const c = (ctrl = new AbortController());
			await loadPreview(c);
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await failWith(err, 'The cleanup');
		} finally {
			busy = false;
		}
	}

	async function saveSettings(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		alert = null;
		status = 'Saving…';
		try {
			hk = await runAction<Housekeeping>('housekeeping.set', { auto_cleanup: autoCleanup, update_check: updateCheck });
			status = `Saved. Automatic cleanup is ${hk.auto_cleanup ? 'on' : 'off'}; the update check is ${hk.update_check ? 'on' : 'off'}.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await failWith(err, 'Saving');
		} finally {
			busy = false;
		}
	}

	const columns = [
		{ key: 'image', label: 'Image' },
		{ key: 'id', label: 'Id' },
		{ key: 'size', label: 'Size' },
		{ key: 'created', label: 'Created' }
	];
</script>

<svelte:head>
	<title>Housekeeping · ServerDock</title>
</svelte:head>

<SettingsNav current="housekeeping" />

<PageHeading>Housekeeping</PageHeading>
<p class="note">Keeps the disk from filling up and tells you when a newer image of an app is published. ServerDock never updates an app by itself.</p>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<FormDialog bind:this={formDialog} />
<StepUpDialog bind:this={stepUp} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the housekeeping settings. {loadError}</p>
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if hk === undefined}
	<p class="note">Loading…</p>
{:else}
	<div class="stack">
		<Card id="cleanup" title="Disk cleanup" testid="cleanup">
			{#snippet actions()}
				<button type="button" onclick={() => load(true)}>Refresh</button>
			{/snippet}
			{#if previewError}
				<p class="note"><span aria-hidden="true">◌</span> Unknown: the preview could not be read. {previewError}</p>
			{:else if !preview}
				<p class="note">Working out what can be removed…</p>
			{:else}
				<p data-testid="cleanup-summary">{preview.summary}</p>
				{#if preview.skipped}<p class="warn"><span aria-hidden="true">▲</span> {preview.skipped}</p>{/if}
				<p class="note">{preview.kept} {preview.kept === 1 ? 'image is' : 'images are'} kept (live, queued, running or recent rollback versions). Sizes are an upper bound: layers shared with kept images stay.</p>
				<ResponsiveTable
					hideCaption
					caption="Images cleanup would remove"
					{columns}
					rows={preview.images}
					rowKey={(i: CleanupImage) => i.id}
					rowLabel={(i: CleanupImage) => i.refs[0] ?? shortImage(i.id)}
					empty="No old images to remove."
				>
					{#snippet cell(i: CleanupImage, key: string)}
						{#if key === 'image'}<code>{i.refs.length ? i.refs.join(', ') : 'untagged'}</code>
						{:else if key === 'id'}<code>{shortImage(i.id)}</code>
						{:else if key === 'size'}{sizeText(i.size)}
						{:else if key === 'created'}{i.created ? absolute(i.created) : 'unknown'}{/if}
					{/snippet}
				</ResponsiveTable>
				<p>
					<button type="button" class="danger-confirm" onclick={cleanUp} aria-disabled={busy || (preview.images.length === 0 && !(preview.build_cache_bytes > 0)) ? 'true' : undefined} aria-describedby="cleanup-why">{busy ? 'Cleaning up…' : 'Clean up now'}</button>
				</p>
				<p id="cleanup-why" class="hint">Needs a fresh two-factor code and typing images. Every cleanup is recorded in the audit log.</p>
			{/if}
		</Card>

		<Card id="daily" title="Daily run" testid="daily">
			<p class="note">{hk.schedule}.</p>
			<p>Last run: {hk.last_run_at ? absolute(hk.last_run_at) : 'not yet'}{#if hk.last_run}{' '}<span aria-hidden="true">{hk.last_run_ok ? '●' : '▲'}</span> {hk.last_run_ok ? '' : 'Problem: '}{hk.last_run}{/if}</p>
			<form onsubmit={saveSettings}>
				<label class="chk"><input type="checkbox" bind:checked={autoCleanup} aria-describedby="auto-h" /> Clean up the disk automatically</label>
				<p id="auto-h" class="hint">Removes what the preview above lists, once a day.</p>
				<label class="chk"><input type="checkbox" bind:checked={updateCheck} aria-describedby="upd-h" /> Check for newer app images</label>
				<p id="upd-h" class="hint">Asks each image's registry once a day whether its tag now points at a newer image, and says so on the service's page. Nothing is pulled or deployed.</p>
				<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save</button></div>
			</form>
		</Card>
	</div>
{/if}

<style>
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
