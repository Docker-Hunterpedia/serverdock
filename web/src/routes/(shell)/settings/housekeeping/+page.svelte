<script lang="ts">
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	// Settings > Housekeeping (plan 0011 steps 3 and 4): disk cleanup with a preview, and the daily run's settings
	// (automatic cleanup, the "update available" check). Cleanup only ever removes images ServerDock pulled that no
	// live, queued, running or kept rollback version uses.
	import { beforeNavigate, goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, signedOutReason, withStepUp } from '../../../../lib/api';
	import AgentOld from '../../../../lib/AgentOld.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import DiskUse from '../../../../lib/DiskUse.svelte';
	import FormDialog from '../../../../lib/FormDialog.svelte';
	import ServerSelect from '../../../../lib/ServerSelect.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { loadErrorMessage } from '../../../../lib/services';
	import { clearBuildCache, WARN_PERCENT } from '../../../../lib/diskuse';
	import { absolute } from '../../../../lib/time';
	import { shortImage, sizeText, type Cleanup, type CleanupImage, type Housekeeping } from '../../../../lib/observe';

	let preview: Cleanup | undefined = $state();
	let hk: Housekeeping | undefined = $state();
	let loadError: string | null = $state(null);
	let previewError: string | null = $state(null);
	let agentOld = $state(false);
	let status = $state('');
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let disk: DiskUse | undefined = $state();
	let usedPct: number | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let busy = $state(false);
	let autoCleanup = $state(true);
	let updateCheck = $state(true);
	let ctrl: AbortController | undefined;
	// Which server's disk the first two cards show and clean; the rest holds for all of them.
	const server = $derived(page.url.searchParams.get('server') ?? '');
	const on = $derived(server ? { server } : {});
	const choose = (s: string) => goto(s ? `?server=${encodeURIComponent(s)}` : page.url.pathname, { reset: false });
	let shownServer: string | undefined;
	/** Another server was chosen on this page: what is read is then said with its name. */
	let switched = $state(false);
	$effect(() => {
		const s = server;
		untrack(() => {
			if (shownServer !== undefined && s !== shownServer && hk) {
				// Another server: nothing of the last one stays on screen.
				preview = undefined;
				previewError = null;
				agentOld = false;
				usedPct = undefined;
				status = '';
				alert = null;
				switched = true;
				ctrl?.abort();
				void loadPreview((ctrl = new AbortController()));
			}
			shownServer = s;
		});
	});

	async function loadPreview(c: AbortController) {
		try {
			preview = await runAction<Cleanup>('cleanup.preview', on, c.signal);
			previewError = null;
			agentOld = false;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) previewError = msg;
			agentOld = e instanceof ApiError && e.code === 'server_agent_old';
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
		setStepUpHandler((why, verb) => stepUp!.ask(why || 'to clean up the disk', verb || 'Clean up'));
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
		formDialog?.close();
		confirmDialog?.close();
	});

	// A confirmation that is open belongs to what was shown when it opened.
	beforeNavigate(() => {
		formDialog?.close();
		confirmDialog?.close();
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

	/** Names the server a result is about, also when the page shows another one by now. */
	const where = (of: string) => (of ? ` on ${of}` : server ? ' on this server' : '');

	async function readAgain() {
		ctrl?.abort();
		await Promise.all([loadPreview((ctrl = new AbortController())), disk?.reload()]);
	}

	async function cleanUp() {
		if (busy || !preview) return;
		if (preview.images.length === 0) {
			status = 'Nothing to remove right now.';
			return;
		}
		const n = preview.images.length;
		// The server is what the dialog names, whatever the page shows by the time it is sent.
		const of = server;
		const input = of ? { server: of } : {};
		// For an enrolled server the words name it, as the server requires.
		const words = of ? `images on ${of}` : 'images';
		const asked = await formDialog?.ask({
			title: of ? `Clean up the disk of ${of} now?` : 'Clean up the disk now?',
			lines: [
				`Removes ${n} old ${n === 1 ? 'image' : 'images'} (up to ${sizeText(preview.images_bytes)}).`,
				'Kept: every live version, anything queued or running, the versions each service keeps (its Versions kept setting), and every image ServerDock did not pull. A removed version of a registry image can still be rolled back to: its image is pulled again.',
				'This needs a fresh two-factor code.'
			],
			label: `Type ${words} to confirm`,
			value: '',
			match: words,
			invalid: `Type ${words} exactly.`,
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
			const out = await withStepUp(() => runAction<Cleanup>('cleanup.run', input, undefined, words), `to clean up the disk${of ? ` of ${of}` : ''}`, 'Clean up');
			// Stopped early is not done; the summary says what was kept and why.
			status = `${out.skipped ? 'Not finished' : 'Done'}${where(of)}: ${out.summary}`;
			await readAgain();
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			await failWith(err, `The cleanup${where(of)}`);
			// Something may have been removed before it failed: what is listed is read again.
			if (!(err instanceof Cancelled)) await readAgain();
		} finally {
			busy = false;
		}
	}

	/** Empty ServerDock's own BuildKit cache: a regenerable cache, so a confirm dialog and no step-up (plan 0019 D10). */
	async function emptyCache(bytes: number | undefined) {
		if (busy) return;
		const ok = await confirmDialog?.ask({
			title: `Empty ServerDock's build cache${bytes !== undefined ? ` (about ${sizeText(bytes)})` : ''}?`,
			lines: ['The next git build downloads and builds everything again, so it takes longer. Nothing else changes.', 'Recorded in the audit log.'],
			confirm: 'Empty build cache',
			danger: true
		});
		if (!ok) {
			status = 'Cancelled. The build cache was not emptied.';
			return;
		}
		busy = true;
		alert = null;
		status = 'Emptying the build cache…';
		try {
			const out = await clearBuildCache();
			const again = await disk?.reload();
			status = `Done: ${out.summary} ${again ? 'Disk use was read again.' : 'Disk use could not be read again: use Refresh.'}`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			if (err instanceof ApiError && err.status !== 401 && err.code !== 'network') {
				// 409 (a build is running; the volume is in use) and 503 carry the server's fixed text: never shown as success.
				status = '';
				alert = `Not emptied: ${err.message}`;
				await tick();
				alerts?.focus();
			} else await failWith(err, 'Emptying the build cache');
		} finally {
			busy = false;
		}
	}

	/** The pointer from the cleanup card to the Disk use card: focus moves to its heading. */
	async function toDiskUse(e: MouseEvent) {
		e.preventDefault();
		const h = document.getElementById('disk-use-title');
		h?.scrollIntoView({ block: 'start' });
		h?.focus();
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

<SettingsSection section="Housekeeping" />
<p class="note">Keeps the disk from filling up and tells you when a newer image of an app is published. ServerDock updates an app by itself only when you turn on auto-update for it.</p>

<Alerts error={alert} links={[]} {status} bind:this={alerts} />
<FormDialog bind:this={formDialog} />
<ConfirmDialog bind:this={confirmDialog} />
<StepUpDialog bind:this={stepUp} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the housekeeping settings. {loadError}</p>
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if hk === undefined}
	<p class="note">Loading…</p>
{:else}
	<div class="stack">
		<ServerSelect id="hk-server" value={server} {choose} />
		{#key server}
			<DiskUse bind:this={disk} bind:usedPct {server} named={switched} canClean={!!preview} {busy} oncleanup={cleanUp} onempty={emptyCache} />
		{/key}

		<div class="duo">
		<Card id="cleanup" wide title={server ? `Disk cleanup on ${server}` : 'Disk cleanup'} testid="cleanup">
			{#snippet actions()}
				<button type="button" onclick={() => load(true)}>Refresh</button>
			{/snippet}
			{#if previewError}
				<p class="note"><span aria-hidden="true">◌</span> Unknown: the preview could not be read. {previewError}</p>
				{#if server && agentOld}<AgentOld {server} />{/if}
			{:else if !preview}
				<p class="note">Working out what can be removed…</p>
			{:else}
				<p data-testid="cleanup-summary">{preview.images.length === 0 ? 'Nothing ServerDock can remove right now.' : preview.summary}</p>
				{#if usedPct !== undefined && usedPct >= WARN_PERCENT}
					<p class="warn" data-testid="cleanup-full">The disk is {usedPct} % full. <a href="#disk-use" onclick={toDiskUse}>Disk use</a> above shows what fills it; most of it is not ServerDock's to remove.</p>
				{/if}
				{#if preview.skipped}<p class="warn"><StatusIcon name="warn" /> {preview.skipped}</p>{/if}
				<p class="note">{preview.kept} {preview.kept === 1 ? 'image is' : 'images are'} kept (live, queued, running or kept rollback versions). Sizes are an upper bound: layers shared with kept images stay.</p>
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
					<button type="button" class="danger-confirm" onclick={cleanUp} aria-disabled={busy || preview.images.length === 0 ? 'true' : undefined} aria-describedby="cleanup-why">{busy ? 'Cleaning up…' : 'Clean up now'}</button>
				</p>
				<p id="cleanup-why" class="hint">You'll confirm with a fresh two-factor code and by typing {server ? `images on ${server}` : 'the word images'}. Every cleanup is recorded in the audit log.</p>
			{/if}
		</Card>

		<Card id="automatic" title="Automatic updates" testid="automatic-updates">
			{#if hk.auto_update.policies === 0}
				<p class="note">No service has auto-update on.</p>
			{:else}
				<p class="note">Auto-update is on for {hk.auto_update.policies} {hk.auto_update.policies === 1 ? 'service' : 'services'}{hk.auto_update.paused ? `; ${hk.auto_update.paused === hk.auto_update.policies && hk.auto_update.paused === 1 ? 'it is' : hk.auto_update.paused + ' of them ' + (hk.auto_update.paused === 1 ? 'is' : 'are')} paused` : ''}.{hk.auto_update.next_run_at ? ` Next may start ${absolute(hk.auto_update.next_run_at)}.` : ''} <a href="/services">Services</a></p>
			{/if}
		</Card>

		<Card id="daily" title="Daily run" testid="daily">
			<p class="note">{hk.schedule}.</p>
			<p>Last run: {hk.last_run_at ? absolute(hk.last_run_at) : 'not yet'}{#if hk.last_run}{' '}{#if hk.last_run_ok}<StatusIcon name="ok" />{:else}<StatusIcon name="error" />{/if} {hk.last_run_ok ? '' : 'Problem: '}{hk.last_run}{/if}</p>
			<form onsubmit={saveSettings}>
				<label class="chk"><input type="checkbox" bind:checked={autoCleanup} aria-describedby="auto-h" /> Clean up the disk automatically</label>
				<p id="auto-h" class="hint">Removes what the preview above lists, once a day.</p>
				<label class="chk"><input type="checkbox" bind:checked={updateCheck} aria-describedby="upd-h" /> Check for newer app images</label>
				<p id="upd-h" class="hint">Asks each image's registry once a day whether its tag now points at a newer image, and says so on the service's page. Nothing is pulled or deployed.</p>
				<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save</button></div>
			</form>
		</Card>
		</div>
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
