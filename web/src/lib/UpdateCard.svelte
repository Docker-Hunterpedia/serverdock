<script lang="ts">
	// "Update available" (plan 0011 step 4): whether the live version's image tag now points at a newer image.
	// Read once when the page opens (no polling); Check now asks the registry. ServerDock never updates by itself.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount } from 'svelte';
	import { ApiError, runAction, signedOutReason } from './api';
	import Badge from './Badge.svelte';
	import Card from './Card.svelte';
	import { isAdmin } from './me.svelte';
	import { UPDATE_WORDS, type Update } from './observe';
	import { absolute } from './time';

	let { service }: { service: string } = $props();
	let row: Update | null | undefined = $state();
	let error = $state('');
	let status = $state('');
	let busy = $state(false);
	let ctrl: AbortController | undefined;

	onMount(async () => {
		ctrl = new AbortController();
		try {
			const out = await runAction<{ services: Update[] }>('updates.list', { service }, ctrl.signal);
			row = out.services[0] ?? null;
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.status === 401) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			error = e instanceof ApiError ? e.message : 'could not be read';
		}
	});
	onDestroy(() => ctrl?.abort());

	async function check() {
		if (busy) return;
		busy = true;
		status = 'Asking the registry…';
		error = '';
		try {
			const out = await runAction<{ services: Update[] }>('updates.check', { service });
			row = out.services[0] ?? null;
			status = row ? `Checked: ${UPDATE_WORDS[row.state]?.word ?? row.state}.` : 'Checked.';
		} catch (e) {
			status = '';
			if (e instanceof ApiError && e.status === 401) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			error = e instanceof ApiError ? (e.code === 'network' ? 'Could not reach the server.' : e.message) : 'The check failed.';
		} finally {
			busy = false;
		}
	}
	const w = $derived(row ? (UPDATE_WORDS[row.state] ?? UPDATE_WORDS.unknown) : undefined);
</script>

<Card id="image-update" title="Image updates" testid="update-card">
	{#snippet actions()}
		<button type="button" onclick={check} aria-disabled={busy ? 'true' : undefined}>{busy ? 'Checking…' : 'Check now'}</button>
	{/snippet}
	{#if error}
		<p class="note"><span aria-hidden="true">◌</span> Unknown: {error}</p>
	{:else if row === undefined}
		<p class="note">Loading…</p>
	{:else if row === null}
		<p class="note">Not checked yet. The daily housekeeping run checks every deployed service, or use Check now.</p>
	{:else if w}
		<p><Badge symbol={w.symbol} icon={w.icon} word={w.word} tone={row.state === 'available' ? 'strong' : row.state === 'unknown' ? 'dashed' : 'normal'} /> <code class="ref">{row.image_ref}</code></p>
		{#if row.detail}<p class="small">{row.detail}</p>{/if}
		<p class="small">Checked {absolute(row.checked_at)}.{' '}{#if row.policy}{row.policy.paused ? 'Auto-update is paused for this service.' : 'Auto-update is on for this service.'}{:else}This service does not update itself.{/if}{#if isAdmin()}{' '}<a href="/services/{service}/settings#h-autoupdate">Auto-update setting</a>{/if}</p>
	{/if}
	<p role="status" class="small">{status}</p>
</Card>

<style>
	.ref {
		overflow-wrap: anywhere;
	}
</style>
