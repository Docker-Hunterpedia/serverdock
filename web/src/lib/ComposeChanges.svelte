<script lang="ts">
	// "What changes in the Compose file" of a preview (plan 0045): read when the person opens the section, not with the
	// page. In the approval dialog `approving` is the commit the code approves.
	import { onDestroy, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import ComposeDiff from './ComposeDiff.svelte';
	import type { ComposeDiffOut } from './composeDiff';
	import StatusIcon from './StatusIcon.svelte';

	let { project, number, commit, approving = false, label = 'What changes in the Compose file' }: { project: string; number: number; commit: string; approving?: boolean; label?: string } = $props();

	let out: ComposeDiffOut | undefined = $state();
	let failed = $state('');
	let open = $state(false);
	let ctrl: AbortController | undefined;
	onDestroy(() => ctrl?.abort());

	// Another preview or a newer commit: what was read is not about it, and the section closes.
	$effect(() => {
		void [project, number, commit];
		untrack(() => {
			ctrl?.abort();
			out = undefined;
			failed = '';
			open = false;
		});
	});

	async function read() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		failed = '';
		out = undefined;
		try {
			const o = await runAction<ComposeDiffOut>('previews.compose_diff', { project, number }, c.signal);
			if (c === ctrl) out = o;
		} catch (e) {
			if (c === ctrl && !c.signal.aborted) failed = e instanceof ApiError ? e.message : 'It could not be read.';
		}
	}
</script>

<details class="more" bind:open ontoggle={(e) => e.currentTarget.open && !out && !failed && void read()}>
	<summary>{label}</summary>
	<div role="status">
		{#if open && !out && !failed}<p>Reading the file…</p>{/if}
		{#if failed}<p><StatusIcon name="warn" /> The changes could not be read: {failed}</p>{/if}
		{#if out && !out.available}<p><StatusIcon name="warn" /> Not shown. {out.message}</p>{/if}
	</div>
	{#if failed}<p><button type="button" onclick={() => void read()}>Try again</button></p>{/if}
	{#if out?.refused?.length}
		<p>Refused places in the file:</p>
		<ul>{#each out.refused as place, i (i)}<li><code><bdi>{place}</bdi></code></li>{/each}</ul>
	{/if}
	{#if out?.commit}
		{#if approving && out.commit !== commit}
			<p class="warn">These changes are of commit <code>{out.commit.slice(0, 7)}</code>, not of the commit you are approving.</p>
		{:else}
			<p>The file at commit <code>{out.commit.slice(0, 7)}</code>.{out.stale ? ' The pull request has a newer commit.' : ''}</p>
		{/if}
	{/if}
	{#if out?.available && out.diff}<ComposeDiff diff={out.diff} />{/if}
</details>

<style>
	code {
		overflow-wrap: anywhere;
	}
</style>
