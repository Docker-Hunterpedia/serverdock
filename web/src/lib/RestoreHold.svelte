<script lang="ts">
	// The apps a state restore held (plan 0046): why, what is held and what confirming starts.
	// One app on its own page, all of them on the Services list. The page says the result.
	import ConfirmDialog from './ConfirmDialog.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { Cancelled } from './api';
	import { isAdmin } from './me.svelte';
	import { MAX_CONFIRM, confirmRestored, confirmedText } from './restorehold';

	let { refs, done, failed }: { refs: string[]; done: (message: string) => void | Promise<void>; failed: (e: unknown) => void | Promise<void> } = $props();

	let dialog: ConfirmDialog | undefined = $state();
	let busy = $state(false);
	export const close = () => dialog?.close();
	const one = $derived(refs.length === 1);
	const batch = $derived(refs.slice(0, MAX_CONFIRM));

	async function confirm() {
		if (busy) return;
		const list = batch;
		const ok = await dialog?.ask({
			title: list.length === 1 ? `Let ${list[0]} run here again?` : `Let ${list.length} apps run here again?`,
			lines: [
				`Ends the hold on: ${list.join(', ')}.`,
				'A stopped app is started, and its scheduled jobs, deploys by webhook or image hook and automatic updates run again.'
			],
			warnings: [`Make sure first that ${list.length === 1 ? 'it does not run' : 'none of them runs'} on another server now. Two copies would write different data.`],
			confirm: 'Confirm'
		});
		if (!ok) return;
		busy = true;
		try {
			const out = await confirmRestored(list);
			await done(confirmedText(out.confirmed));
		} catch (e) {
			if (!(e instanceof Cancelled)) await failed(e);
		} finally {
			busy = false;
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />

<section class="banner" data-testid="restore-hold" aria-labelledby="hold-h">
	<h2 id="hold-h"><StatusIcon name="warn" /> Held after a restore</h2>
	<p>ServerDock was restored from a backup, and {one ? 'this app was' : `these ${refs.length} apps were`} not running then. {one ? 'It' : 'They'} may have been moved to another server since.</p>
	<p>Nothing of {one ? 'it' : 'them'} starts by itself: no scheduled job, no deploy by webhook or image hook, no automatic update, and a stopped app is not started.{#if isAdmin()}{' '}{one ? 'A deploy by hand also ends the hold.' : 'A deploy by hand also ends the hold of that app.'}{/if}</p>
	{#if !one}
		<ul>
			{#each refs as r (r)}<li><code>{r}</code></li>{/each}
		</ul>
		{#if refs.length > MAX_CONFIRM}<p>The button confirms the first {MAX_CONFIRM}. Use it again for the others.</p>{/if}
	{/if}
	{#if isAdmin()}
		<p><button type="button" onclick={confirm} aria-disabled={busy ? 'true' : undefined}>{one ? 'Confirm: it may run here' : 'Confirm: they may run here'}</button></p>
	{:else}
		<p>An administrator has to confirm this.</p>
	{/if}
</section>

<style>
	h2 {
		margin: 0;
		font-size: 1rem;
	}
	section {
		overflow-wrap: anywhere;
	}
</style>
