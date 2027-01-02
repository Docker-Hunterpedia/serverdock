<script lang="ts">
	// The line about a commit that was not built here, and the warnings about the repository (plan 0066).
	import { identitySentence, problemSentence, warningSentence, type PushCheck } from './pushcheck';
	import StatusIcon from './StatusIcon.svelte';
	import { absolute } from './time';

	/** blocked: the id of the words why Deploy is unavailable. */
	let { check, busy, blocked, deploy }: { check: PushCheck; busy: boolean; blocked?: string; deploy?: () => void } = $props();
</script>

{#if check.warning}
	<div class="banner wrap" data-testid="repo-warning">
		<p><StatusIcon name="warn" /> {warningSentence(check)}{#if check.warning_at}{' '}<span class="hint">Seen {absolute(check.warning_at)}.</span>{/if}</p>
	</div>
{/if}
{#if check.commit}
	<div class="banner wrap" data-testid="newer-commit">
		<p><StatusIcon name="info" /> There is a newer commit on <code>{check.branch}</code>: <code>{check.commit.slice(0, 7)}</code>. It was not built here. Checked {absolute(check.checked_at)}.{#if deploy}{' '}<button type="button" onclick={deploy} aria-disabled={busy || blocked ? 'true' : undefined} aria-describedby={blocked}>Deploy<span class="sr"> the newer commit</span></button>{/if}</p>
		{#if check.identity}<p>{identitySentence(check)}</p>{/if}
		<p class="hint">Not built can also mean that the commit asks for no build, or that the branch was moved back.</p>
	</div>
{:else if check.problem}
	<p class="banner wrap" data-testid="push-check-failed"><StatusIcon name="warn" /> {problemSentence(check)}</p>
{/if}

<style>
	/* A long branch or host name must not widen the page. */
	.wrap {
		overflow-wrap: anywhere;
	}
</style>
