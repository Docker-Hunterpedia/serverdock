<script lang="ts">
	// "What changes in the Compose file" of a preview (plan 0045): read when the person opens the section, not with the
	// page. In the approval dialog `approving` is the commit the code approves.
	import { onDestroy, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import ComposeDiff from './ComposeDiff.svelte';
	import type { ComposeDiffOut } from './composeDiff';
	import StatusIcon from './StatusIcon.svelte';

	// `since` is what else of the preview the answer depends on: its state and the commits approved and applied.
	let { project, number, commit, since = '', approving = false, label = 'What changes in the Compose file' }: { project: string; number: number; commit: string; since?: string; approving?: boolean; label?: string } = $props();

	let out: ComposeDiffOut | undefined = $state();
	let failed = $state('');
	let open = $state(false);
	let ctrl: AbortController | undefined;
	let summary: HTMLElement | undefined = $state();
	onDestroy(() => ctrl?.abort());

	/** The answer is of another commit than the one the code approves. */
	const older = $derived(approving && !!out?.commit && out.commit !== commit);
	const short = (sha: string | undefined) => (sha ?? '').slice(0, 7);
	/** What the status says when the answer arrives: the list itself is not announced. */
	const result = (d: NonNullable<ComposeDiffOut['diff']>) =>
		d.services.length
			? `Changes read: ${d.services.length} service${d.services.length === 1 ? '' : 's'} listed${d.services.some((s) => s.fields.some((f) => f.host)) ? ', new access to the server' : ''}.`
			: 'Changes read: no service is listed as different.';
	const outcome = $derived(out?.available && out.diff ? result(out.diff) : '');
	const sentence = (s: string | undefined) => (s ? s[0].toUpperCase() + s.slice(1) : '');

	/** The button goes away with the failure: the focus is put where it stays first. */
	function again() {
		summary?.focus();
		void read();
	}

	// Another preview, a newer commit or another state: what was read is not about it, and the section closes.
	$effect(() => {
		void [project, number, commit, since];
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

<!-- "Not shown" is read again at the next opening: it can have been approved or rebuilt since. -->
<details class="more" bind:open ontoggle={(e) => e.currentTarget.open && !failed && (!out || !out.available) && void read()}>
	<summary bind:this={summary}>{label}</summary>
	<div role="status">
		{#if open && !out && !failed}<p>Reading the file…</p>{/if}
		{#if failed}<p><StatusIcon name="warn" /> The changes could not be read: {failed}</p>{/if}
		{#if out && !out.available}<p><StatusIcon name="warn" /> Not shown. {sentence(out.message)}</p>{/if}
		{#if older}<p class="warn">These changes are of commit <code>{short(out?.commit)}</code>, not of the commit you are approving.</p>{/if}
		{#if outcome}<p>{outcome}</p>{/if}
	</div>
	{#if failed}<p><button type="button" onclick={again}>Try again</button></p>{/if}
	{#if out?.commit && !older}
		<p>The file at commit <code>{short(out.commit)}</code>.{out.stale ? ' The pull request has a newer commit.' : ''}</p>
	{/if}
	{#if older && (out?.refused?.length || out?.diff)}
		<!-- Folded, so that nobody takes it for what is approved. -->
		<details class="more">
			<summary>Changes of the older commit {short(out?.commit)}</summary>
			{@render answer()}
		</details>
	{:else}
		{@render answer()}
	{/if}
</details>

{#snippet answer()}
	{#if out?.refused?.length}
		<p>Refused places in the file:</p>
		<ul>{#each out.refused as place, i (i)}<li><code><bdi>{place}</bdi></code></li>{/each}</ul>
	{/if}
	{#if out?.available && out.diff}<ComposeDiff diff={out.diff} />{/if}
{/snippet}

<style>
	code {
		overflow-wrap: anywhere;
	}
</style>
