<script lang="ts">
	import { screen } from './screen.svelte';
	import Line from './Line.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import Mark from './Mark.svelte';
	// Service > Settings > Storage (plan 0005 step 14): the mounts of the service, what is saved and what is not.
	// Nothing is saved until Save storage.
	// Each Add group is its own form, so Enter in an Add field never submits Save storage.
	import { beforeNavigate, goto } from '$app/navigation';
	import { onMount, tick, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import Alerts from './Alerts.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import {
		MAX_MOUNTS,
		STATE_WORDS,
		checkBindSource,
		checkTarget,
		checkVolumeName,
		isDirty,
		newRow,
		rowFromMount,
		sameMount,
		sourceOf,
		volumesFor,
		type MountRow
	} from './mounts';
	import type { ServiceCtx } from './servicectx.svelte';
	import { BIND_DOCS_URL, mutationMessage, type DeployGet, type DockerInfo, type Mount, type ServiceChange, type SetVolumesInput } from './services';

	let { ctx, docker }: { ctx: ServiceCtx; docker: DockerInfo | undefined } = $props();
	const svc = $derived(ctx.service!);

	let rows: MountRow[] = $state([]);
	let status = $state('');
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let busy = $state(false);
	let offer = $state(false);
	/** A save said bind mounts are off on this server: the Add bind mount form is replaced by the note. */
	let refusedBinds = $state(false);
	// Off from the start when the server says so (system.docker); a refusal at save stays as the fallback.
	const bindsOff = $derived(refusedBinds || docker?.binds_enabled === false);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let leaving = false;

	// Add volume
	let vname = $state('');
	let vpath = $state('');
	let vro = $state(false);
	let vErr: Record<string, string> = $state({});
	// Add bind mount
	let bsrc = $state('');
	let bpath = $state('');
	let bro = $state(true);
	let bErr: Record<string, string> = $state({});

	const dirty = $derived(isDirty(rows));
	const shown = $derived(rows);
	const kept = $derived(rows.filter((r) => r.state !== 'removed' && r.state !== 'detached'));
	const writable = $derived(kept.find((r) => !r.read_only));

	async function fetchLiveMounts(): Promise<Mount[] | undefined> {
		const n = ctx.live?.number;
		if (!n) return undefined;
		try {
			const d = await runAction<DeployGet>('deploys.get', { service: ctx.ref, number: n });
			return (d.config?.mounts ?? []) as Mount[];
		} catch {
			return undefined;
		}
	}

	/** Rows from what is saved. A saved mount is Attached when the live deploy runs it, else it applies at the next deploy. */
	async function build() {
		const ref = ctx.ref;
		const saved = svc.volumes ?? [];
		const pending = svc.pending_changes?.includes('storage') ?? false;
		const live = ctx.live && pending ? await fetchLiveMounts() : undefined;
		const couldNotCheck = !!ctx.live && pending && live === undefined;
		if (ref !== ctx.ref) return;
		const stateOf = (m: Mount): MountRow['state'] => {
			if (!ctx.live) return 'saved';
			if (!pending) return 'attached';
			if (couldNotCheck) return 'unknown';
			return live && live.some((l) => sameMount({ kind: m.kind === 'bind' ? 'bind' : 'volume', name: m.name ?? '', path: m.path ?? '', target: m.target, read_only: !!m.read_only }, l)) ? 'attached' : 'saved';
		};
		rows = [
			...saved.map((m) => rowFromMount(m, stateOf(m))),
			...(svc.detached_volumes ?? []).filter((d) => !saved.some((m) => m.kind === 'volume' && m.name === d.name)).map((d) => rowFromMount({ kind: 'volume', name: d.name, target: d.target }, 'detached'))
		];
	}
	onMount(() => void untrack(build));

	// ---- leaving with unsaved rows ---------------------------------------------------
	beforeNavigate((nav) => {
		confirmDialog?.close();
		if (!dirty || leaving) return;
		if (nav.willUnload) {
			nav.cancel(); // the browser asks by itself (see beforeunload below)
			return;
		}
		const to = nav.to?.url;
		if (!to) return;
		nav.cancel();
		void (async () => {
			const ok = await confirmDialog?.ask({
				title: 'Leave this page?',
				lines: [`You have unsaved storage changes for ${ctx.ref}. Leaving discards them. Nothing has been saved or changed on the server.`],
				confirm: 'Leave and discard',
				danger: true
			});
			if (ok) {
				leaving = true;
				await goto(to);
			}
		})();
	});
	$effect(() => {
		const warn = (e: BeforeUnloadEvent) => {
			if (dirty) e.preventDefault();
		};
		window.addEventListener('beforeunload', warn);
		return () => window.removeEventListener('beforeunload', warn);
	});

	// ---- the rows ---------------------------------------------------------------------
	const act = (r: MountRow) => (r.state === 'added' ? 'Discard' : r.state === 'removed' ? 'Undo remove' : r.state === 'detached' ? 'Reattach' : 'Remove');
	const prior = new Map<number, MountRow['state']>();

	async function change(r: MountRow) {
		const label = sourceOf(r);
		if (r.state === 'added') {
			const at = rows.indexOf(r);
			rows = rows.filter((x) => x !== r);
			status = `Discarded ${label}. It was not saved.`;
			await tick();
			const next = rows[at] ?? rows[at - 1];
			(next ? document.getElementById(`m-act-${next.key}`) : document.getElementById('s-vname'))?.focus();
		} else if (r.state === 'removed') {
			r.state = prior.get(r.key) ?? 'saved';
			status = `${label} is back in the list.`;
		} else if (r.state === 'detached') {
			if (kept.length >= MAX_MOUNTS) {
				status = `A service has at most ${MAX_MOUNTS} mounts.`;
				return;
			}
			if (kept.some((k) => k.kind === 'volume' && k.name === r.name)) {
				status = `${label} is already in the list.`;
				return;
			}
			rows = [...rows.filter((x) => x !== r), newRow('volume', r.name, r.target, r.read_only)];
			status = `Reattached ${label}, not saved yet. Its data is still on this server.`;
		} else {
			prior.set(r.key, r.state);
			r.state = 'removed';
			status = `Removed ${label}, not saved yet.`;
		}
		offer = false;
	}

	async function addVolume(e: SubmitEvent) {
		e.preventDefault();
		const errs: Record<string, string> = {};
		const name = vname.trim();
		const target = vpath.trim();
		errs.vname = checkVolumeName(name);
		errs.vpath = checkTarget(target);
		if (!errs.vname && kept.some((k) => k.kind === 'volume' && k.name === name)) errs.vname = 'This service already has a volume with this name.';
		if (!errs.vpath && kept.some((k) => k.target === target)) errs.vpath = 'Another mount already uses this path.';
		if (kept.length >= MAX_MOUNTS) errs.vname = `A service has at most ${MAX_MOUNTS} mounts.`;
		for (const k of Object.keys(errs)) if (!errs[k]) delete errs[k];
		vErr = errs;
		if (Object.keys(errs).length) {
			await tick();
			document.getElementById(errs.vname ? 's-vname' : 's-vpath')?.focus();
			return;
		}
		rows = [...rows.filter((r) => !(r.state === 'detached' && r.name === name)), newRow('volume', name, target, vro)];
		vname = '';
		vpath = '';
		vro = false;
		offer = false;
		status = `Added volume ${name} at ${target}, not saved yet.`;
		await tick();
		document.getElementById('s-vname')?.focus();
	}

	async function addBind(e: SubmitEvent) {
		e.preventDefault();
		const errs: Record<string, string> = {};
		const src = bsrc.trim();
		const target = bpath.trim();
		errs.bsrc = checkBindSource(src);
		errs.bpath = checkTarget(target);
		if (!errs.bsrc && kept.some((k) => k.kind === 'bind' && k.path === src)) errs.bsrc = 'This folder is already mounted in this service.';
		if (!errs.bpath && kept.some((k) => k.target === target)) errs.bpath = 'Another mount already uses this path.';
		if (kept.length >= MAX_MOUNTS) errs.bsrc = `A service has at most ${MAX_MOUNTS} mounts.`;
		for (const k of Object.keys(errs)) if (!errs[k]) delete errs[k];
		bErr = errs;
		if (Object.keys(errs).length) {
			await tick();
			document.getElementById(errs.bsrc ? 's-bsrc' : 's-bpath')?.focus();
			return;
		}
		rows = [...rows, newRow('bind', src, target, bro)];
		bsrc = '';
		bpath = '';
		offer = false;
		status = `Added bind mount ${src} at ${target}, not saved yet.`;
		await tick();
		document.getElementById('s-bsrc')?.focus();
	}

	// ---- Save storage -------------------------------------------------------------------
	async function save() {
		if (busy || !ctx.idle()) return;
		status = '';
		summary = null;
		links = [];
		if (!dirty) {
			status = 'Nothing to save: the list is as it is saved.';
			return;
		}
		const ref = ctx.ref;
		const input: SetVolumesInput = { service: ref, volumes: volumesFor(rows) };
		const removedVolumes = rows.filter((r) => r.state === 'removed' && r.kind === 'volume');
		busy = true;
		status = 'Saving the mounts…';
		try {
			const out = await runAction<ServiceChange>('services.set_volumes', input);
			if (ref !== ctx.ref) return;
			ctx.service = out.service;
			await ctx.load(false);
			await build();
			const forcedBy = (out.service.volumes ?? []).find((m) => !m.read_only);
			const stopFirst = forcedBy && svc.strategy !== 'stop_first' ? ` Because ${forcedBy.kind === 'bind' ? forcedBy.path : forcedBy.name} is writable, the next deploy runs stop-first: the app is briefly down.` : '';
			status = `Saved. The new mounts apply at the next deploy.${stopFirst}${removedVolumes.length ? ` ${removedVolumes.length === 1 ? 'The removed volume' : 'The removed volumes'} stay on this server with their data.` : ''}`;
			offer = true;
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await ctx.fail(err);
				return;
			}
			const msg = mutationMessage(err);
			if (err.status === 409 && /bind mounts are off/i.test(msg)) {
				refusedBinds = true;
				rows = rows.filter((r) => !(r.state === 'added' && r.kind === 'bind'));
				summary = 'Nothing was saved. Bind mounts are off on this server, so the bind mounts you added were removed from this list. Your other changes are still here: use Save storage again.';
			} else if (err.code === 'network') {
				summary = 'Could not reach the server. The save may or may not have gone through: use Refresh on this service to check the saved mounts before trying again.';
			} else summary = `Nothing was saved: ${msg}`;
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}

	async function deployNow() {
		await ctx.deployNow();
		if (!ctx.error) offer = false;
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />

<section aria-labelledby="h-storage">
	<h2 id="h-storage" tabindex="-1">Storage</h2>
	<p class="note">Mounts keep data when the container is replaced. Nothing here is saved until you choose Save storage. Saved changes are used by the next deploy.</p>
	<Alerts error={summary} {links} {status} bind:this={alerts} />
	{#if dirty}<p class="note unsaved" data-testid="storage-unsaved"><span aria-hidden="true">○</span> You have unsaved storage changes. Leaving this page asks first.</p>{/if}
	{#if offer}
		{#if !ctx.noStart}<p class="deploy-now"><button type="button" class="primary" onclick={deployNow} aria-disabled={ctx.busy ? 'true' : undefined}>Deploy now</button></p>{/if}
	{/if}

	{#if shown.length === 0}
		<div class="empty-state" data-testid="storage-empty">
			<h3>No mounts</h3>
			<p>Every deploy starts with an empty file system: data written inside the container is lost when it is replaced. Add a volume for data you keep, such as a database folder.</p>
		</div>
	{:else if !screen.wide}
		<ul class="mounts-phone" role="list" aria-label="Mounts of {ctx.ref}" data-testid="mounts">
			{#each shown as r (r.key)}
				{const st = $derived(STATE_WORDS[r.state])}
				<li data-mount={sourceOf(r)}>
					<Line facts={[r.kind === 'bind' ? 'Bind' : 'Volume', `at ${r.target}`, r.read_only ? 'read-only' : 'read-write', r.state === 'detached' && 'removed from the service: the data is kept; add the same name to reattach it']}>
						{#snippet name()}<code>{sourceOf(r)}</code>{/snippet}
						{#snippet badge()}<span><Mark symbol={st.symbol} icon={st.icon} /> {st.word}</span>{/snippet}
						{#snippet action()}<button type="button" class="line-button" id="m-act-{r.key}" onclick={() => change(r)} aria-disabled={busy ? 'true' : undefined}>{act(r)}<span class="sr"> {sourceOf(r)}</span></button>{/snippet}
					</Line>
				</li>
			{/each}
		</ul>
	{:else}
		<table class="rt s64" data-testid="mounts">
			<caption>Mounts of {ctx.ref}</caption>
			<thead>
				<tr>
					<th scope="col">Source</th>
					<th scope="col">Path in the container</th>
					<th scope="col">Access</th>
					<th scope="col">State</th>
					<th scope="col"><span class="sr">Actions</span></th>
				</tr>
			</thead>
			<tbody>
				{#each shown as r (r.key)}
					{const st = $derived(STATE_WORDS[r.state])}
					<tr data-mount={sourceOf(r)}>
						<th scope="row"><span class="kind">{r.kind === 'bind' ? 'Bind' : 'Volume'}</span> <code>{sourceOf(r)}</code></th>
						<td data-label="Path in the container"><code>{r.target}</code></td>
						<td data-label="Access">{r.read_only ? 'Read-only' : 'Read-write'}</td>
						<td data-label="State">
							<span><Mark symbol={st.symbol} icon={st.icon} /> {st.word}</span>
							{#if r.state === 'detached'}<span class="hint block-hint">Removed from the service. The data is kept; add the same name to reattach it.</span>{/if}
						</td>
						<td class="nolabel">
							<button type="button" id="m-act-{r.key}" onclick={() => change(r)} aria-disabled={busy ? 'true' : undefined}>{act(r)}<span class="sr"> {sourceOf(r)}</span></button>
						</td>
					</tr>
				{/each}
			</tbody>
		</table>
	{/if}

	<form novalidate onsubmit={addVolume} class="add" aria-labelledby="h-addvol">
		<h3 id="h-addvol">Add volume</h3>
		<Field id="s-vname" label="Volume name" bind:value={vname} autocomplete="off" error={vErr.vname} hint="Lowercase letters, digits and -. It becomes sd-…-{vname.trim() || 'uploads'} on this server." />
		<Field id="s-vpath" label="Path in the container" bind:value={vpath} autocomplete="off" error={vErr.vpath} hint="An absolute path, for example /data." />
		<label class="chk"><input type="checkbox" bind:checked={vro} /> Read-only</label>
		<div class="actions"><button type="submit">Add volume</button></div>
	</form>

	{#if bindsOff}
		<p class="note" id="binds-off" data-testid="binds-off"><span aria-hidden="true">○</span> Bind mounts are off on this server. <a href={BIND_DOCS_URL} target="_blank" rel="noopener noreferrer" class="docs">How to turn them on (opens GitHub)</a></p>
	{:else}
		<form novalidate onsubmit={addBind} class="add" aria-labelledby="h-addbind">
			<h3 id="h-addbind">Add bind mount</h3>
			<Field id="s-bsrc" label="Folder on this server" bind:value={bsrc} autocomplete="off" error={bErr.bsrc} hint="Must be inside a bind root that ServerDock was started with (--bind-root) and pass the safety checks. If bind mounts are off on this server, saving says so." />
			<Field id="s-bpath" label="Path in the container" bind:value={bpath} autocomplete="off" error={bErr.bpath} />
			<label class="chk"><input type="checkbox" bind:checked={bro} /> Read-only</label>
			<div class="actions"><button type="submit">Add bind mount</button></div>
		</form>
	{/if}

	<div class="notices" data-testid="storage-notices">
		<p class="warn-line"><StatusIcon name="warn" /> A volume is copied only when you back it up, by hand or on a schedule, under Volume backups on this page.</p>
		<p class="hint">A service with a writable mount deploys stop-first. If a deploy is interrupted, the old container may already have been stopped with at most {svc.stop_grace_s} s of stop grace.</p>
		<p class="hint">Read-only is recursive only where the kernel supports it (Linux 5.12 or later). On an older kernel, a mount inside the bind path can stay writable.</p>
		{#if writable && svc.strategy !== 'stop_first'}<p class="hint" data-testid="storage-forces"><span aria-hidden="true">◆</span> {sourceOf(writable)} is writable{dirty ? ': once saved, the next deploy runs stop-first.' : ', so deploys run stop-first.'}</p>{/if}
	</div>

	<div class="actions">
		<button type="button" class="primary" id="s-save" onclick={save} aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save storage'}</button>
	</div>
</section>

<style>
	h3 {
		font-size: 1.0625rem;
		margin: 0 0 0.5rem;
	}
	.empty-state {
		border: 1px dashed var(--field);
		border-radius: 0.75rem;
		padding: 1.5rem;
		margin: 0 0 1rem;
	}
	.empty-state h3 {
		margin-top: 0;
	}
	.empty-state p {
		margin: 0 0 0.75rem;
	}
	.add {
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		padding: 0.75rem 1rem;
		margin: 0 0 1rem;
	}
	.chk {
		display: inline-flex;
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
	.warn-line {
		border-left: 4px solid var(--field);
		padding-left: 0.75rem;
		font-weight: 600;
	}
	.notices {
		margin: 1rem 0 0;
	}
	.kind {
		font-weight: 700;
	}
	.block-hint {
		display: block;
		margin: 0.25rem 0 0;
	}
	.deploy-now {
		margin: 0 0 1rem;
	}
	.docs {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	table {
		width: 100%;
		border-collapse: collapse;
		margin: 0 0 1rem;
	}
	caption {
		text-align: left;
		font-weight: 700;
		padding: 0.5rem 0;
	}
	th,
	td {
		text-align: left;
		vertical-align: top;
		padding: 0.5rem 0.75rem;
		border-bottom: 1px solid var(--field);
		overflow-wrap: anywhere;
	}
	thead th {
		background: var(--surface);
	}
	@media (max-width: 63.99rem) {
		table,
		tbody,
		tr,
		th,
		td,
		caption {
			display: block;
		}
		thead {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
		}
		tr {
			border: 1px solid var(--field);
			border-radius: 0.5rem;
			padding: 0.75rem 1rem;
			background: var(--surface);
			margin: 0 0 0.75rem;
		}
		th,
		td {
			border: 0;
			padding: 0.25rem 0;
		}
		tbody th[scope='row'] {
			font-weight: 700;
			margin: 0 0 0.25rem;
		}
		td::before {
			content: attr(data-label);
			display: block;
			color: var(--muted);
		}
		td.nolabel::before {
			display: none;
		}
	}
	.mounts-phone {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
	}
	.mounts-phone li {
		padding: 0.875rem 0;
		border-top: 1px solid var(--line);
	}
	.mounts-phone li:first-child {
		border-top: 0;
	}
</style>
