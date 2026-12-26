<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// The prune dialogs of the Docker page (plan 0022 D8, ADR 0025). One dialog for the five kinds: it reads the
	// preview when it opens, lists exactly what would go, and sends only what is ticked after a typed confirmation
	// and a fresh two-factor code (the page's step-up handler). The result is said once it is known, item by item;
	// nothing here claims success before the answer. Volumes start with nothing ticked and have no Select all.
	import { tick } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp, type ActionInput } from './api';
	import { bytes, confirmText, on, outcomeWord, readPreview, utcDate, utcTime, type Kind, type Preview, type PreviewItem, type PruneResult } from './docker';
	import AgentOld from './AgentOld.svelte';
	import Field from './Field.svelte';
	import { currentOpener } from './opener';

	type Props = { server: string; onDone: () => void };
	let { server, onDone }: Props = $props();

	const uid = $props.id();
	let dialog: HTMLDialogElement | undefined = $state();
	let cancelBtn: HTMLButtonElement | undefined = $state();
	let closeBtn: HTMLButtonElement | undefined = $state();
	let field: HTMLInputElement | undefined = $state();
	let kind = $state<Kind>('containers');
	/** The server the dialog was opened for: the address can change while it is open. */
	let at = $state('');
	let phase: 'loading' | 'error' | 'ready' | 'running' | 'done' = $state('loading');
	let preview: Preview | undefined = $state();
	let loadError = $state('');
	let picked: Record<string, boolean> = $state({});
	let typed = $state('');
	let ack = $state(false);
	let result: PruneResult | undefined = $state();
	let failure = $state('');
	let agentOld = $state(false);
	const tooOld = (e: unknown) => e instanceof ApiError && e.code === 'server_agent_old';
	let unsure = $state(false);
	let status = $state('');
	let hint = $state('');
	let opener: HTMLElement | null = null;
	let ctrl: AbortController | undefined;
	let changed = false;

	const TITLES: Record<Kind, string> = {
		containers: 'Remove stopped containers',
		images: 'Remove unused images',
		volumes: 'Delete unused volumes',
		networks: 'Remove unused networks',
		build_cache: "Empty Docker's build cache"
	};
	const NOUN: Record<Kind, [string, string]> = {
		containers: ['container', 'containers'],
		images: ['image', 'images'],
		volumes: ['volume', 'volumes'],
		networks: ['network', 'networks'],
		build_cache: ['entry', 'entries']
	};
	const noun = (n: number) => `${n} ${NOUN[kind][n === 1 ? 0 : 1]}`;

	const items = $derived(preview?.items ?? []);
	const chosen = $derived(items.filter((i) => picked[i.ref]));
	const sendItems = $derived(kind === 'build_cache' ? (preview?.build_cache ? [{ ref: 'build_cache', fingerprint: preview.build_cache.cutoff }] : []) : chosen.map((i) => ({ ref: i.ref, fingerprint: i.fingerprint })));
	const want = $derived(confirmText(kind, sendItems, at));
	const matches = $derived(typed.trim() === want && sendItems.length > 0 && (kind !== 'volumes' || ack));
	const total = $derived(chosen.reduce((a, i) => a + (i.bytes ?? 0), 0));
	const unknownSize = $derived(chosen.some((i) => i.bytes == null));
	const labels = $derived(Object.fromEntries(items.map((i) => [i.ref, i.label])));
	const stoppedOrUnsure = $derived(!!result && (!!result.stopped || result.unknown! > 0));

	export async function open(k: Kind) {
		opener = currentOpener();
		kind = k;
		at = server;
		phase = 'loading';
		preview = undefined;
		picked = {};
		typed = '';
		ack = false;
		result = undefined;
		failure = '';
		agentOld = false;
		unsure = false;
		loadError = '';
		changed = false;
		status = 'Reading Docker…';
		await tick();
		dialog?.showModal();
		cancelBtn?.focus();
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const p = await readPreview(k, at, c.signal);
			if (c !== ctrl) return;
			preview = p;
			picked = Object.fromEntries(p.items.map((i) => [i.ref, !!i.preselect]));
			phase = 'ready';
			status = '';
		} catch (e) {
			if (c !== ctrl) return;
			loadError = e instanceof ApiError ? e.message : 'Docker could not be read.';
			agentOld = tooOld(e);
			phase = 'error';
			status = '';
		}
	}

	/** The page moved on: closed, unless a removal runs. */
	export function close() {
		if (dialog?.open && phase !== 'running') finish();
	}

	function finish() {
		ctrl?.abort();
		if (dialog?.open) dialog.close();
		const back = opener;
		if (back?.isConnected) back.focus();
		if (changed) onDone();
	}
	function setAll(on: boolean) {
		picked = Object.fromEntries(items.map((i) => [i.ref, on]));
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (phase !== 'ready') return;
		if (!matches) {
			hint = kind === 'volumes' && !ack ? 'Tick "I understand" and type the confirmation.' : `Type ${want} exactly.`;
			status = '';
			await tick();
			status = hint;
			field?.focus();
			return;
		}
		phase = 'running';
		failure = '';
		agentOld = false;
		status = 'Removing…';
		const input: ActionInput<'docker.prune'> = { kind, items: sendItems, ...on(at) };
		if (kind === 'build_cache') input.cutoff = preview!.build_cache!.cutoff;
		try {
			const out = await withStepUp(() => runAction<PruneResult>('docker.prune', input, undefined, want), `to remove from Docker${at ? ` on ${at}` : ''}`, 'Remove');
			result = out;
			changed = true;
			status = out.summary;
		} catch (err) {
			if (err instanceof Cancelled) {
				phase = 'ready';
				status = 'Cancelled. Nothing was removed.';
				await tick();
				field?.focus();
				return;
			}
			agentOld = tooOld(err);
			if (err instanceof ApiError && err.code === 'network') {
				unsure = true;
				changed = true;
				failure = 'The connection to ServerDock was lost before it answered. Use Refresh to check, then open the preview again if needed.';
			} else if (err instanceof ApiError && err.status === 409) {
				failure = err.message;
				phase = 'ready';
				status = '';
				await tick();
				field?.focus();
				return;
			} else {
				failure = err instanceof ApiError ? err.message : 'The removal could not be run.';
			}
		}
		phase = 'done';
		await tick();
		closeBtn?.focus();
	}

	const lead: Record<Kind, string> = {
		containers: "These containers are stopped and are not ServerDock's. Removing a container deletes its own files (shown as size). Its volumes are kept; unused ones then show under Volumes.",
		images: "No container uses these images, and they are not ServerDock's. Untagged ones are ticked. A tagged image can usually be pulled again, so it is your choice.",
		volumes: '',
		networks: "No container, running or stopped, uses these networks, and they are not ServerDock's. Networks use no disk space.",
		build_cache: "This is the cache of builds run with Docker on the server itself (for example docker build). ServerDock's own build cache is emptied in Settings › Housekeeping."
	};
	const verb = $derived(kind === 'volumes' ? 'Delete' : kind === 'build_cache' ? 'Empty' : 'Remove');
	const confirmLabel = $derived(kind === 'build_cache' ? 'Empty build cache' : `${verb} ${noun(sendItems.length)}`);
</script>

<dialog bind:this={dialog} aria-labelledby="pd-h-{uid}" aria-describedby="pd-d-{uid}" oncancel={(e) => { e.preventDefault(); if (phase !== 'running') finish(); }} onclose={() => (phase === 'running' ? dialog?.showModal() : undefined)}>
	<form onsubmit={submit} novalidate aria-busy={phase === 'loading' || phase === 'running'}>
		<h2 id="pd-h-{uid}">{TITLES[kind]}{at ? ` on ${at}` : ''}</h2>
		<div id="pd-d-{uid}">
			{#if kind === 'volumes'}
				<p class="warn"><b><StatusIcon name="warn" /> This deletes data.</b> A volume holds an app's files, such as a database. No container uses these now, but an app you start later may expect them. ServerDock has no backup of them. Tick each one you are sure about. At most 20 at a time.</p>
			{:else if lead[kind]}
				<p>{lead[kind]}</p>
			{/if}
		</div>
		<div role="status" class="sr">{status}</div>

		{#if phase === 'loading'}
			<p>Reading Docker…</p>
		{:else if phase === 'error'}
			<p role="alert" class="unknown"><span aria-hidden="true">◌</span> <span><b>Status unknown:</b> {loadError} Close this and use Refresh to try again. Nothing was removed.</span></p>
			{#if agentOld}<AgentOld server={at} />{/if}
		{:else if preview && phase !== 'done'}
			<p class="why">Read at {utcTime(preview.sampled_at)}. {kind === 'containers' ? 'Containers that start before you confirm are kept. ' : ''}{preview.users_checked ? "The container list was too long to read whole, so each item's users were read one by one. " : ''}{preview.note ?? ''}</p>
			{#if kind === 'build_cache'}
				{#if preview.build_cache && preview.build_cache.entries > 0}
					<p><b>{preview.build_cache.entries} cache entries not in use, about {bytes(preview.build_cache.bytes)}.</b>{preview.build_cache.oldest && preview.build_cache.newest ? ` Last used between ${utcDate(preview.build_cache.oldest)} and ${utcDate(preview.build_cache.newest)}.` : ''} Entries used after you opened this are kept. The next build that needed them takes longer.</p>
				{:else}
					<p>Nothing to clean up here: no build cache entry is unused.</p>
				{/if}
			{:else if items.length === 0}
				<p>Nothing to clean up here.</p>
			{:else}
				<fieldset disabled={phase === 'running'}>
					<legend>{preview.listed ? `At least ${preview.total}` : preview.truncated ? `The first ${items.length} of ${preview.total}` : items.length} unused {NOUN[kind][items.length === 1 ? 0 : 1]}{kind === 'volumes' ? ', none selected unless you tick them' : ''}{preview.listed ? `, from the first ${preview.listed} ${NOUN[kind][1]} Docker listed` : ''}</legend>
					{#if preview.listed}<p class="why">Docker's list was cut: only the first {preview.listed} {NOUN[kind][1]} were looked at, and {items.length} are shown. Clean up again afterwards to see the rest.</p>{:else if preview.truncated}<p class="why">Only {items.length} are shown. Clean up again afterwards to see the rest.</p>{/if}
					{#if kind !== 'volumes'}
						<div class="selbar"><button type="button" onclick={() => setAll(true)}>Select all</button><button type="button" onclick={() => setAll(false)}>Select none</button></div>
					{/if}
					<p class="count" role="status">{chosen.length} of {items.length} selected</p>
					<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
					<div class="list" tabindex="0" role="group" aria-label="{TITLES[kind]}: tick each item">
						{#each items as it (it.ref)}
							{@render row(it)}
						{/each}
					</div>
				</fieldset>
				{#if kind === 'images' || kind === 'containers'}
					<p class="total"><span>Frees {unknownSize ? 'at least' : (preview.bytes_wording ?? 'about')} (an estimate{kind === 'images' ? ': shared layers are kept' : ''})</span> <b>{bytes(total)}</b></p>
				{:else if kind === 'volumes'}
					<p class="total"><span>Deletes {noun(chosen.length)}{unknownSize ? ', size not all known' : ', about'}</span> <b>{unknownSize ? '' : bytes(total)}</b></p>
				{/if}
			{/if}
			{#if kind === 'volumes' && items.length > 0}
				<label class="chk"><input type="checkbox" bind:checked={ack} /> <span>I understand: the data in {chosen.length === 1 ? 'this volume is' : 'these volumes is'} deleted for good, and ServerDock has no backup of it.</span></label>
			{/if}
			{#if sendItems.length > 0}
				<Field
					id="pd-t-{uid}"
					label={kind === 'volumes' && sendItems.length === 1 && !at ? `Type the volume's name, ${want}, to confirm` : `Type ${want} to confirm`}
					bind:value={typed}
					bind:el={field}
					hint="The number follows what you tick. Then you confirm with a two-factor code. Recorded in the audit log."
					autocomplete="off"
				/>
			{/if}
		{:else if phase === 'done'}
			{#if failure}
				<div class="result strong" role={unsure ? 'alert' : 'alert'}>
					<h3>{#if unsure}<span aria-hidden="true">◌</span>{:else}<StatusIcon name="warn" />{/if} {unsure ? 'The removal may or may not have happened.' : 'Nothing was removed.'}</h3>
					<p>{failure}</p>
					{#if agentOld}<AgentOld server={at} />{/if}
				</div>
			{:else if result}
				<div class="result" class:strong={stoppedOrUnsure} role={stoppedOrUnsure ? 'alert' : 'status'}>
					<h3>{#if stoppedOrUnsure}<StatusIcon name="warn" />{:else}<span aria-hidden="true">✓</span>{/if} {result.summary}</h3>
					{#if result.stopped || result.unknown}<p>Docker or the agent stopped answering. Use Refresh to see what is there now.</p>{/if}
					<ul>
						{#each result.outcomes as o (o.ref)}
							<li><span>{labels[o.ref] ?? o.ref}</span><em>{outcomeWord[o.status] ?? o.status}{o.reason ? `: ${o.reason}` : ''}</em></li>
						{/each}
					</ul>
				</div>
			{/if}
		{/if}

		<div class="actions">
			{#if phase === 'done'}
				<button type="button" class="primary" bind:this={closeBtn} onclick={finish}>Close</button>
			{:else}
				<button type="button" bind:this={cancelBtn} aria-disabled={phase === 'running' ? 'true' : undefined} onclick={() => phase !== 'running' && finish()}>Cancel</button>
				{#if phase === 'ready' && sendItems.length > 0}
					<button type="submit" class="danger-confirm" aria-disabled={!matches ? 'true' : undefined} aria-describedby="pd-t-{uid}-hint">{confirmLabel}</button>
				{:else if phase === 'running'}
					<button type="submit" class="danger-confirm" aria-disabled="true">Working…</button>
				{/if}
			{/if}
		</div>
	</form>
</dialog>

{#snippet row(it: PreviewItem)}
	<!-- the whole row is the label: one large target, and the checkbox is never covered by its own row -->
	<label class="item">
		<input type="checkbox" bind:checked={picked[it.ref]} />
		<span class="txt">{it.label}{#if it.detail}<small>{it.detail}</small>{/if}{#if it.pull_again}<small>tagged · can usually be pulled again</small>{/if}</span>
		<span class="size">{it.bytes == null ? (kind === 'volumes' ? '◌ Size not reported by Docker' : '') : bytes(it.bytes)}</span>
	</label>
{/snippet}

<style>
	dialog {
		width: min(40rem, calc(100vw - 2rem));
		max-height: calc(100dvh - 2rem);
		overflow-y: auto;
		padding: 1.5rem;
		color: var(--text);
		background: var(--surface);
		border: 2px solid var(--field);
		border-radius: 0.75rem;
		overflow-wrap: anywhere;
	}
	dialog::backdrop {
		background: var(--qr-fg);
		opacity: 0.5;
	}
	h2 {
		margin-top: 0;
	}
	.warn {
		border: 2px solid var(--text);
		border-radius: 0.5rem;
		padding: 0.75rem 1rem;
	}
	.why,
	.count {
		color: var(--faint);
		font-size: 0.875rem;
		margin: 0.25rem 0;
	}
	.unknown {
		border: 1px dashed var(--faint);
		border-radius: 0.5rem;
		padding: 0.75rem 1rem;
	}
	fieldset {
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		margin: 0.75rem 0;
		padding: 0.5rem 0.75rem 0.75rem;
	}
	legend {
		font-weight: 600;
		padding: 0 0.25rem;
	}
	.selbar {
		display: flex;
		gap: 0.5rem;
		flex-wrap: wrap;
	}
	.list {
		max-height: 16rem;
		overflow-y: auto;
		border-top: 1px solid var(--line);
	}
	.item {
		display: flex;
		align-items: flex-start;
		gap: 0.75rem;
		padding: 0.5rem 0.25rem;
		border-bottom: 1px solid var(--line);
		cursor: pointer;
	}
	.item input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0.65rem 0 0;
		flex: none;
	}
	.item .txt {
		flex: 1 1 auto;
		min-width: 0;
		padding: 0.4rem 0;
		min-height: var(--target);
	}
	.item small {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.size {
		flex: none;
		padding-top: 0.5rem;
		font-variant-numeric: tabular-nums;
		color: var(--muted);
		text-align: right;
		max-width: 9rem;
	}
	.total {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		font-weight: 600;
	}
	.chk {
		display: flex;
		align-items: flex-start;
		gap: 0.5rem;
		min-height: var(--target);
		margin: 0.5rem 0;
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0.15rem 0 0;
		flex: none;
	}
	.result {
		border: 1px solid var(--text);
		border-radius: 0.5rem;
		padding: 0.75rem 1rem;
	}
	.result.strong {
		border-width: 2px;
	}
	.result h3 {
		margin: 0 0 0.5rem;
		font-size: 1rem;
	}
	.result ul {
		list-style: none;
		margin: 0.5rem 0 0;
		padding: 0;
		max-height: 14rem;
		overflow-y: auto;
	}
	.result li {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		padding: 0.25rem 0;
		border-bottom: 1px solid var(--line);
	}
	.result em {
		font-style: normal;
		color: var(--muted);
		text-align: right;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		justify-content: flex-end;
		margin-top: 1rem;
	}
</style>
