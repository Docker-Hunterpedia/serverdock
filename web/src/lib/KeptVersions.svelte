<script lang="ts">
	import Line from './Line.svelte';
	import ActionRow from './ActionRow.svelte';
	import RefreshButton from './RefreshButton.svelte';
	// "Kept versions" (plan 0019 D4, D5): the images a service keeps for rollback, with Delete per version and
	// Delete all but live. Read once when the page opens (one services.versions call, no polling); Refresh asks
	// again. A delete is destructive: a confirm dialog (or the typed reference), then the action. The
	// result is said only after the server answers, in the page's one status region.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, changedSince, runAction } from './api';
	import Badge from './Badge.svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import FormDialog from './FormDialog.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';
	import { can } from './me.svelte';
	import { useService } from './servicectx.svelte';
	import { imageParts, loadErrorMessage } from './services';
	import {
		builtHere,
		deletableVersions,
		deleteOneSpec,
		doneText,
		getVersions,
		ifDeletedText,
		isBusyReason,
		stateWords,
		sizeCell,
		sumSizes,
		upTo,
		versionNumber,
		versionRef,
		type Removed,
		type Version,
		type Versions
	} from './versions';
	import { sizeText } from './observe';

	const ctx = useService();
	let data: Versions | undefined = $state();
	let loadError: string | null = $state(null);
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let refreshBox: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await getVersions(ctx.ref, c.signal);
			if (c !== ctrl) return;
			data = out;
			loadError = null;
			if (announce) ctx.say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		confirmDialog?.close();
		formDialog?.close();
	});

	const versions = $derived(data?.versions ?? []);
	const busyWhy = $derived(versions.find((v) => isBusyReason(v.why_not))?.why_not);
	const deletable = $derived(deletableVersions(versions));
	const deletableSize = $derived(sumSizes(deletable));
	// Deleting versions needs an administrator; a member reads the list.
	const may = can('services.remove_versions');
	const columns = [
		{ key: 'version', label: 'Version' },
		{ key: 'image', label: 'Image', phone: 'detail' },
		{ key: 'size', label: 'Size', phone: 'row' },
		{ key: 'state', label: 'State', phone: 'state' },
		{ key: 'rollback', label: 'Rollback', phone: 'row' },
		...(may ? [{ key: 'actions', label: 'Actions', phone: 'actions' }] : [])
	];
	const others = (v: Version) => v.deploys.slice(1).map((n) => `#${n}`).join(', ');
	/** Why this row's Delete is off (a version that is not deletable always carries the server's reason). */
	const whyOff = (v: Version) => (v.deletable ? '' : (v.why_not ?? 'This version cannot be deleted now.'));
	const whyId = (v: Version, view: string) => (isBusyReason(v.why_not) ? 'kv-busy' : `kv-why-${versionNumber(v)}-${view}`);

	/** One answer for both flows. `what` is how the failure names the action. */
	async function remove(input: { image_ids?: string[]; all_but_live?: boolean }, what: string) {
		const ref = ctx.ref;
		const end = ctx.begin('Delete request sent, waiting for the answer…');
		if (!end) return;
		let changed = '';
		try {
			// The exact service reference goes in SD-Confirm.
			const out = await runAction<Removed>('services.remove_versions', { service: ref, ...input }, undefined, ref);
			if (ctx.ref !== ref) return;
			await Promise.all([load(), ctx.load(false)]);
			if (ctx.ref !== ref) return;
			ctx.say(doneText(out));
			await tick();
			refreshBox?.querySelector('button')?.focus();
		} catch (e) {
			if (ctx.ref !== ref) return;
			if (e instanceof ApiError && e.code === 'network') {
				await ctx.alert('Could not reach the server. The delete may or may not have happened: use Refresh to check.');
			} else {
				await ctx.fail(e);
				changed = changedSince(e);
				if (changed) await load();
				else if (e instanceof ApiError && e.status !== 401) void load(); // what the refusal was about may have changed
			}
		} finally {
			end();
		}
		if (changed && ctx.ref === ref) await deleteAll(changed);
	}

	async function deleteOne(v: Version) {
		if (!v.deletable || !ctx.idle()) return;
		const ref = ctx.ref;
		const ok = await confirmDialog?.ask(deleteOneSpec(ref, v, !!ctx.service?.git));
		if (!ok || ctx.ref !== ref) {
			ctx.say('Cancelled. Nothing was deleted.');
			return;
		}
		await remove({ image_ids: [v.image_id] }, `version #${versionNumber(v)}`);
	}

	async function deleteAll(why?: string) {
		if (deletable.length === 0 || !ctx.idle()) return;
		const ref = ctx.ref;
		const n = deletable.length;
		const ids = deletable.map((v) => v.image_id);
		const here = deletable.filter((v) => v.if_deleted === 'unavailable');
		const keptList = versions.filter((v) => v.state !== 'live' && !v.deletable).map((v) => `#${versionNumber(v)}: ${v.why_not ?? 'kept'}`);
		const lines = [...(why ? [why] : []), `${n} ${n === 1 ? 'version' : 'versions'}, ${upTo(deletableSize)}.`];
		if (here.length) lines.push(`${here.length} ${here.length === 1 ? 'was' : 'were'} built here or ${here.length === 1 ? 'has' : 'have'} no recorded digest, so ${here.length === 1 ? 'it' : 'they'} can no longer be rolled back to (${here.map((v) => `#${versionNumber(v)}`).join(', ')}). The others are pulled again from their registry by digest.`);
		else lines.push('Each is pulled again from its registry by digest when you roll back to it.');
		lines.push('Recorded in the audit log.');
		const r = await formDialog?.ask({
			title: `Delete every version of ${ref} except the live one?`,
			lines,
			...(keptList.length ? { list: { heading: 'Kept, not deletable now:', items: keptList } } : {}),
			label: `Type ${ref} to confirm`,
			value: '',
			match: ref,
			invalid: `Type ${ref} exactly as shown, then choose Delete ${n} ${n === 1 ? 'version' : 'versions'}.`,
			confirm: `Delete ${n} ${n === 1 ? 'version' : 'versions'}`,
			confirmHint: `Delete ${n} ${n === 1 ? 'version' : 'versions'} works once the name above matches exactly.`,
			danger: true
		});
		if (!r?.ok || ctx.ref !== ref) {
			ctx.say('Cancelled. Nothing was deleted.');
			return;
		}
		await remove({ all_but_live: true, image_ids: ids }, 'versions');
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

<Card id="kept-versions" title="Kept versions" testid="kept-versions">
	{#snippet actions()}
		<span class="refresh" bind:this={refreshBox}><RefreshButton label="Refresh kept versions" onclick={() => load(true)} /></span>
	{/snippet}
	{#if loadError}
		<p class="note"><span aria-hidden="true">◌</span> Status unknown: the kept versions could not be read. {loadError}</p>
	{:else if !data}
		<p class="note">Reading the images of {ctx.ref}…</p>
	{:else}
		<p class="note" data-testid="kv-summary">Keeps the live version and up to {data.keep_versions} others · {versions.length} on this server · up to {sizeText(data.total_bytes)}</p>
		{#if busyWhy}<p class="warn" id="kv-busy" data-testid="kv-busy"><span aria-hidden="true">…</span> {busyWhy}</p>{/if}
		<ResponsiveTable
			hideCaption
			caption="Images of {ctx.ref} on this server, newest first. {data.note}"
			{columns}
			rows={versions}
			rowKey={(v: Version) => v.image_id}
			rowLabel={(v: Version) => `Version #${versionNumber(v)}`}
			empty="No images of this service are on this server yet."
		>
			{#snippet phone(v: Version)}
				{const w = $derived(stateWords(v))}
				<Line about="for version #{versionNumber(v)}" facts={[sizeCell(v.size), builtHere(versionRef(v)) && `built here from ${ctx.service?.git ? 'git' : 'an upload'}`, v.deploys.length > 1 && `also ${others(v)}`, v.shared_with?.length ? `also used by ${v.shared_with.join(', ')}` : '', v.rollback && ifDeletedText(v)]}>
					{#snippet name()}Version #{versionNumber(v)}{/snippet}
					{#snippet badge()}<Badge symbol={w.symbol} icon={w.icon} word={w.word} tone={w.tone} />{/snippet}
					{#snippet note()}<code>{versionRef(v)}</code>{#if !v.deletable && !isBusyReason(v.why_not)}<p id={whyId(v, 'cards')}>{whyOff(v)}</p>{/if}{/snippet}
					{#snippet action()}{#if v.deletable || isBusyReason(v.why_not)}<button type="button" class="line-button" onclick={() => deleteOne(v)} aria-disabled={!v.deletable || ctx.busy ? 'true' : undefined}>Delete<span class="sr"> version #{versionNumber(v)}</span></button>{/if}{/snippet}
				</Line>
			{/snippet}
			{#snippet cell(v: Version, key: string, view: 'table' | 'cards')}
				{#if key === 'version'}
					<b>#{versionNumber(v)}</b>{#if v.deploys.length > 1}{' '}<span class="small">also {others(v)}</span>{/if}
				{:else if key === 'image'}
					<code class="ref">{#each imageParts(versionRef(v)) as part, i (i)}{part}<wbr />{/each}</code>
					{#if builtHere(versionRef(v))}<span class="small">built here from {ctx.service?.git ? 'git' : 'an upload'}</span>{/if}
				{:else if key === 'size'}
					{sizeCell(v.size)}
				{:else if key === 'state'}
					{const w = $derived(stateWords(v))}
					<Badge symbol={w.symbol} icon={w.icon} word={w.word} tone={w.tone} />
					{#if v.shared_with?.length}<span class="small">Also used by {v.shared_with.join(', ')}</span>{/if}
				{:else if key === 'rollback'}
					{#if !v.rollback}<span aria-hidden="true">—</span><span class="sr">Not applicable: {v.state === 'live' ? 'the live version' : 'the app was moved'}</span>
					{:else}{ifDeletedText(v)}{/if}
				{:else if key === 'actions'}
					{#if !v.deletable && !isBusyReason(v.why_not)}<span class="sr" id={whyId(v, view)}>{whyOff(v)}</span>{/if}
					<button type="button" onclick={() => deleteOne(v)} aria-disabled={!v.deletable || ctx.busy ? 'true' : undefined} aria-describedby={!v.deletable ? whyId(v, view) : undefined}>Delete<span class="sr"> version #{versionNumber(v)}</span></button>
				{/if}
			{/snippet}
		</ResponsiveTable>
		{#if !may}<p class="hint">Deleting a version needs an administrator.</p>{:else}
		<ActionRow name="Free the space">
			<span id="kv-all-d">Keeps only the live version. You confirm by typing {ctx.ref}.</span>
			{#snippet action()}<button type="button" class="danger-confirm" onclick={() => deleteAll()} aria-disabled={deletable.length === 0 || ctx.busy ? 'true' : undefined} aria-describedby={deletable.length === 0 ? (busyWhy ? 'kv-busy kv-all-d' : 'kv-none kv-all-d') : 'kv-all-d'}>Delete all but live{deletableSize !== undefined ? ` (${upTo(deletableSize)})` : ''}</button>{/snippet}
		</ActionRow>
		{#if deletable.length === 0 && !busyWhy && versions.length > 0}<p id="kv-none" class="hint">Nothing else can be deleted now: only the live version and versions that are in use or kept by another service remain.</p>{/if}
		{/if}
		<p class="hint">{data.note}</p>
	{/if}
</Card>

<style>
	/* The Image cell's reference wraps at its slashes; a slightly smaller face keeps the table to one screen width. */
	.ref {
		font-size: 0.8125rem;
	}
	:global(td) button {
		white-space: nowrap;
	}
</style>
