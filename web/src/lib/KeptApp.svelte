<script lang="ts">
	// General of an app that is only kept (plan 0046): moved away, or left by a move that failed.
	// What it is, where the app lives, what its server still holds, and its volumes, so that one
	// knows what a delete is about.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError } from './api';
	import Card from './Card.svelte';
	import { bytes, readInventory, readVolumeSizes } from './docker';
	import { isAdmin } from './me.svelte';
	import { getMove, movePath, serverWord, type Move } from './moves';
	import { sureOfServer } from './services';
	import type { Service } from './services';

	let { svc }: { svc: Service } = $props();

	const moved = $derived(!svc.move_left);
	const server = $derived(svc.server && svc.server !== 'local' ? svc.server : '');
	const where = $derived(server || 'this server');
	const Where = $derived(server || 'This server');
	const volumes = $derived.by(() => {
		const used = (svc.volumes ?? []).flatMap((v) => (v.kind === 'volume' && v.name ? [{ name: v.name, at: v.target, detached: false }] : []));
		return [...used, ...(svc.detached_volumes ?? []).filter((d) => !used.some((v) => v.name === d.name)).map((d) => ({ name: d.name, at: d.target, detached: true }))];
	});

	// What is not on a server that is not connected and checked is not known.
	const sure = $derived(sureOfServer(svc));
	/** The move that made this app what it is: undefined while read, null when there is none to read. */
	let move: Move | null | undefined = $state();
	let moveFailed = $state(false);

	let sizes: Record<string, number> | undefined = $state();
	let reading = $state(false);
	let note = $state('');
	const ctrl = new AbortController();
	onDestroy(() => ctrl.abort());

	onMount(() => {
		if (!isAdmin()) return;
		if (!svc.move_id) return void (move = null);
		getMove(svc.move_id, ctrl.signal).then(
			(m) => (move = m),
			() => (moveFailed = true)
		);
	});

	/** Asked for by a press: Docker measures every volume of that server, which can take minutes. */
	async function showSizes() {
		if (reading) return;
		reading = true;
		note = `Reading the sizes from Docker on ${where}. This can take a while.`;
		try {
			const [inv, out] = await Promise.all([readInventory(false, server, ctrl.signal), readVolumeSizes(server, ctrl.signal)]);
			const size = new Map(out.volumes.filter((v) => v.size_known).map((v) => [v.name, v.size ?? 0]));
			sizes = {};
			for (const v of inv.volumes) {
				if (!v.managed.links?.some((l) => l.project === svc.project && l.service === svc.name)) continue;
				// Docker's name is sd-<install>-s<service>-<name>.
				const short = /-s\d+-(.+)$/.exec(v.name)?.[1];
				const n = size.get(v.name);
				if (short && n !== undefined) sizes[short] = n;
			}
			note = 'Sizes read.';
		} catch (e) {
			note = e instanceof ApiError ? `The sizes could not be read: ${e.message}` : 'The sizes could not be read.';
		} finally {
			reading = false;
		}
	}
</script>

<Card landmark={false} subpage id="c-kept" title={moved ? 'This app was moved' : move?.mode === 'copy' ? 'Left by a copy that failed' : 'Left by a move that failed'} testid="card-kept">
	<div class="cardtext">
		<p data-testid="moved-card">
			{#if !moved}The {move?.mode === 'copy' ? 'copy' : 'move'} that made this app did not finish, so it starts nothing.
			{:else if sure}Nothing of it runs on {where}: the app was moved to another server.
			{:else}The app was moved to another server. {Where} is not connected or not checked yet: a container may still run there until it is back.{/if}
		</p>
		<h3>Where the app lives now</h3>
		<p data-testid="kept-where">
			{#if !isAdmin()}An administrator can see where the move went.
			{:else if move}
				{#if !moved}
					{move.mode === 'copy' ? `Copy #${move.id} did not finish: the original is` : `Move #${move.id} did not switch: the app stayed`} {#if move.from}<a href="/services/{move.from}">{move.from}</a>{:else}an app that was deleted since{/if} on {serverWord(move.from_server)}.
				{:else if move.to}
					Move #{move.id} moved it to {serverWord(move.to_server)}, where it is <a href="/services/{move.to}">{move.to}</a>.
				{:else}
					Move #{move.id} moved it to {serverWord(move.to_server)}. The app there was deleted since.
				{/if}
				<a class="line" href={movePath(move.id)}>{move.state === 'switched' && move.mode === 'move' ? `See move #${move.id}, or go back` : `See ${move.mode === 'copy' ? 'copy' : 'move'} #${move.id}`}</a>
			{:else if move === null}No move of it is recorded, so that is not known here.
			{:else if moveFailed}The move could not be read just now. Use Refresh to try again.
			{:else}Reading the move…{/if}
		</p>
		<h3>What {where} still holds</h3>
		{#if moved}
			<p>{Where} still holds its variables, files and data. Copies can survive a delete: change the secrets if you do not trust that server.{#if sure}{' '}No container uses the data now, so <code>docker volume prune -a</code> there would delete it.{/if}</p>
		{:else}
			<p>{Where} may still hold what was copied for this app. ServerDock removes it when {server || 'that server'} is connected, or delete it under Settings.</p>
		{/if}
		{#if volumes.length}
			<ul role="list" class="vols" aria-label="Volumes">
				{#each volumes as v (v.name)}
					<li>
						<code>{v.name}</code> at <code>{v.at}</code>{v.detached ? ' (detached earlier)' : ''}
						{#if sizes}<span class="size">{sizes[v.name] === undefined ? 'Size not known' : bytes(sizes[v.name])}</span>{/if}
					</li>
				{/each}
			</ul>
			{#if isAdmin()}
				<button type="button" onclick={showSizes} aria-disabled={reading ? 'true' : undefined}>{sizes ? 'Read sizes again' : 'Show sizes'}</button>
				<p class="hint" role="status">{note}</p>
			{/if}
		{:else}
			<p>It has no volumes.</p>
		{/if}
	</div>
</Card>

<style>
	h3 {
		font-size: 1rem;
		margin: 1rem 0 0.25rem;
	}
	p {
		overflow-wrap: anywhere;
	}
	.line {
		display: flex;
		align-items: center;
		min-height: var(--target);
	}
	.vols {
		list-style: none;
		padding: 0;
		overflow-wrap: anywhere;
	}
	.vols li {
		padding: 0.375rem 0;
		border-top: 1px solid var(--line);
	}
	.size {
		display: block;
		color: var(--muted);
		font-size: 0.875rem;
	}
</style>
