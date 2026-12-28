<script lang="ts">
	// The top of every page of the move: the preview line, the heading with its actions, and where you are.
	import type { Snippet } from 'svelte';
	import PageHeading from '../../PageHeading.svelte';
	import GuideLink from '../GuideLink.svelte';
	import PreviewNote from '../PreviewNote.svelte';
	import { move, startOver } from './move.svelte';

	type Props = { title: string; sub: string; step?: number; failure?: boolean; actions?: Snippet; links?: Snippet };
	let { title, sub, step, failure = false, actions, links }: Props = $props();

	const STEPS = [
		['Check', 'check'],
		['Choose', 'choose'],
		['Copy and test', 'copy'],
		['Switch', 'switch'],
		['Finish', 'finish']
	];
	const JUMPS: [string, string][] = [
		['Start', '/preview/import'],
		['Check', '/preview/import/check?from=dokploy&where=here&records=&version=&server='],
		['Check, records read', '/preview/import/check?from=dokploy&where=here&records=read&version=&server='],
		['Check, unknown version', '/preview/import/check?from=dokploy&version=unknown'],
		['Check, small server', '/preview/import/check?from=dokploy&version=&server=small'],
		['Check, Coolify', '/preview/import/check?from=coolify&records=&version='],
		['Choose', '/preview/import/choose?from=dokploy&where=here&state=new'],
		['Copy, not started', '/preview/import/copy?state=chosen'],
		['Copy, one app failed', '/preview/import/copy?state=copyfail'],
		['Switch', '/preview/import/switch?from=dokploy&where=here&state=copied'],
		['Switch, halfway', '/preview/import/switch?where=here&state=half'],
		['Switch, another server', '/preview/import/switch?where=other&state=copied'],
		['Finish, not yet', '/preview/import/finish?where=here&state=half'],
		['Finish, ports', '/preview/import/finish?where=here&state=switched'],
		['Finish, old container unreachable', '/preview/import/finish?where=here&state=switched&old=unreachable'],
		['Finish, done', '/preview/import/finish?where=here&state=done'],
		['Banner on the project list', '/preview/import/banner']
	];
</script>

<PreviewNote {failure}>
	<a href="/preview/import" onclick={startOver}>Start over</a>
	<details>
		<summary>Jump to</summary>
		<ul role="list">
			{#each JUMPS as [label, href] (label)}<li><a {href} onclick={(e) => e.currentTarget.closest('details')?.removeAttribute('open')}>{label}</a></li>{/each}
		</ul>
	</details>
	{@render links?.()}
</PreviewNote>

<div class="head">
	<div>
		<PageHeading>{title}</PageHeading>
		<p class="sub">{sub}</p>
	</div>
	<div class="actions">
		{@render actions?.()}
		<GuideLink />
	</div>
</div>

{#if step}
	<nav class="steps" aria-label="Steps of the move">
		<ol role="list">
			{#each STEPS as [label, path], i (path)}
				<li><a href="/preview/import/{path}" aria-current={i + 1 === step ? 'step' : undefined}>{i + 1}. {label}</a></li>
			{/each}
		</ol>
		<p>{move.where === 'here' ? 'This server' : 'Another server'}. This move is saved: you can leave and come back.</p>
	</nav>
{/if}

<style>
	details {
		position: relative;
	}
	summary {
		padding: 0.5rem 0.25rem;
		color: var(--muted);
		font-weight: 500;
	}
	ul {
		position: absolute;
		right: 0;
		z-index: 6;
		width: max-content;
		max-width: 15rem;
		max-height: 60vh;
		overflow: auto;
		margin: 0;
		padding: 0.375rem;
		list-style: none;
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.625rem;
	}
	ul a {
		display: block;
		padding: 0.375rem 0.625rem;
		border-radius: 0.4375rem;
		text-decoration: none;
	}
	ul a:hover {
		background: var(--surface-2);
	}
	.steps {
		margin: 0 0 1.25rem;
		border-bottom: 1px solid var(--line);
	}
	ol {
		display: flex;
		flex-wrap: wrap;
		gap: 0 1.5rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.steps a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		color: var(--muted);
		font-weight: 500;
		text-decoration: none;
		border-bottom: 2px solid transparent;
	}
	.steps a[aria-current] {
		color: var(--text);
		font-weight: 650;
		border-bottom-color: var(--text);
	}
	.steps p {
		margin: 0;
		padding: 0.375rem 0 0.5rem;
		border-top: 1px solid var(--line);
		color: var(--faint);
		font-size: 0.8125rem;
	}
	@media (max-width: 56.24rem) {
		ol {
			gap: 0 1rem;
		}
		summary {
			padding-block: 0.75rem;
		}
		/* "Jump to" starts a line here, so its list opens to the right. */
		details ul {
			right: auto;
			left: 0;
		}
	}
</style>
