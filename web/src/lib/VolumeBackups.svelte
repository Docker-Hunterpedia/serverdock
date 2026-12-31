<script lang="ts">
	// Service > Settings > Volume backups (plan 0042, B). A copy goes into a target; a restore fills a new volume beside the one
	// in use; a switch puts it in use and keeps the old one. Read when the page opens, on Refresh and after a change.
	import { onDestroy, onMount } from 'svelte';
	import { runAction } from './api';
	import { focusStatus } from './focus';
	import { isAdmin } from './me.svelte';
	import type { ServiceCtx } from './servicectx.svelte';
	import type { Targets } from './targets';
	import { previewNumber } from './previews';
	import { remoteSays, restoreNews } from './volumes';
	import VolumeItem from './VolumeItem.svelte';
	import type { Volumes } from './volumes';

	let { ctx }: { ctx: ServiceCtx } = $props();

	const svc = $derived(ctx.service!);
	const mounts = $derived(svc.volumes ?? []);
	const binds = $derived(mounts.filter((m) => m.kind === 'bind'));
	const preview = $derived(previewNumber(svc.environment) > 0);
	/** The enrolled server the app runs on, '' for this server. */
	const remote = $derived(svc.server && svc.server !== 'local' ? svc.server : '');

	let list: Volumes | undefined = $state();
	let targets: Targets['targets'] = $state([]);
	let failed = $state(false);
	/** A restore that moved on since the last read, to be said once the page's own refresh has spoken. */
	let news = $state('');
	let ctrl: AbortController | undefined;

	async function load(): Promise<boolean> {
		if (!isAdmin()) return true;
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await runAction<Volumes>('volumes.list', { service: ctx.ref }, c.signal);
			const t = await runAction<Targets>('backups.targets', {}, c.signal).then(
				(x) => x.targets,
				() => []
			);
			if (c !== ctrl) return false;
			news = restoreNews(list, out);
			list = out;
			targets = t;
			failed = false;
			return true;
		} catch {
			if (c !== ctrl) return false;
			// what is shown stays, so that nothing typed is lost, and is said to be old
			failed = true;
			return false;
		}
	}
	// Other sections of the same page read again on Refresh too.
	let before: (() => void) | undefined;
	onMount(() => {
		before = ctx.extraRefresh;
		ctx.extraRefresh = () => (before?.(), void load());
		void load();
	});
	onDestroy(() => {
		ctx.extraRefresh = before;
		ctrl?.abort();
	});

	$effect(() => {
		if (news && !ctx.loading && !ctx.busy) {
			ctx.say(`Updated. ${news}`);
			news = '';
		}
	});

	/** One action: says what it answered, and reads the volumes again. */
	async function act(label: string, run: () => Promise<string>): Promise<boolean> {
		const done = ctx.begin(label);
		if (!done) return false;
		try {
			const said = await run();
			const read = await load();
			news = ''; // what the action says covers it
			ctx.say(read ? said : `${said} The volumes could not be read again: choose Refresh.`);
			await focusStatus();
			return true;
		} catch (e) {
			await load();
			news = '';
			await ctx.fail(e);
			return false;
		} finally {
			done();
		}
	}
</script>

{#if mounts.length || list?.volumes.length}
	<section aria-labelledby="h-volbackups" data-testid="volume-backups">
		<h2 id="h-volbackups">Volume backups</h2>
		{#if !isAdmin()}
			<p>Volume backups, restores, switches and kept volumes need a signed-in administrator.</p>
		{:else}
			<p>A copy is compressed, encrypted, sent to a backup target and read back. A restore fills a new volume beside the one in use: nothing is overwritten.</p>
			{#if remote}<p data-testid="volume-remote">This app runs on {remote}. {remoteSays}</p>{/if}
			{#if failed}
				<p class="note">◌ {list ? 'The volumes could not be read again: what is shown may be out of date.' : 'Unknown: the volumes could not be read.'} Choose Refresh to try again.</p>
			{:else if !list}
				<p class="note">Reading the volumes…</p>
			{/if}
			{#if list}
				{#if !list.target}<p>No backup target is saved, so volumes cannot be backed up. <a href="/settings/backups/storage">Set one in Settings › Backups › Storage</a>.</p>{/if}
				{#each list.volumes as v (v.name)}
					<VolumeItem service={ctx.ref} {preview} server={remote} {v} {targets} hasTarget={list.target} busy={ctx.busy} {act} say={(s) => ctx.say(s)} fail={(e) => ctx.fail(e)} />
				{/each}
			{/if}
		{/if}
		{#if binds.length}
			<p class="long">Not backed up (folders of the server): {binds.map((m) => m.target).join(', ')}.</p>
		{/if}
	</section>
{/if}

<style>
	.long {
		overflow-wrap: anywhere;
	}
</style>
