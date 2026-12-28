<script lang="ts">
	// PREVIEW (phase 3, S9): a failed deploy explained without AI, with a question ready for the person's own AI.
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import GuideLink from '../../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../../lib/preview/PreviewNote.svelte';
	import RiskDialog from '../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../lib/preview/RunDialog.svelte';
	import { copyText } from '../../../../lib/copy';

	const QUESTION = 'My app shop/api failed to deploy on ServerDock: deploy 18 stopped because it reached its 512 MB memory limit. Please look at the log of deploy 18, the memory use of shop/api over the last day and what changed since deploy 17, then tell me whether to raise the limit or fix the app.';
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let asked = $state(false);
	let copied = $state('');
	let fixed = $state(false);

	async function ask() {
		asked = true;
		try {
			await copyText(QUESTION);
			copied = 'Copied. Paste it into your AI.';
		} catch {
			copied = 'It could not be copied, so select the text below.';
		}
	}
	async function raise() {
		const ok = await risk?.ask({ title: 'Raise the limit of shop/api to 1 GB?', happens: 'shop/api may use up to 1 GB, and is deployed again.', keeps: 'Version 17 keeps running until the new one is ready.', confirm: 'Raise the limit to 1 GB', code: false });
		if (!ok) return;
		job?.run({ title: 'Deploying shop/api again', steps: ['Saving the limit', 'Building', 'Starting', 'Checking that it answers'], done: 'shop/api is running version 19 with a 1 GB limit.', failed: 'The deploy failed again. Version 17 keeps running.', onDone: () => (fixed = true) });
	}
</script>

<svelte:head><title>Deploy 18 of shop/api · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">shop / api</p>
		<PageHeading>Deploy 18 <Badge icon="error" word="Failed" tone="strong" /></PageHeading>
		<p class="sub">Today at 14:02. Version 17 keeps running.</p>
	</div>
	<div class="actions"><GuideLink /></div>
</div>
<PreviewNote />

<div class="stack">
	<Card id="why" title="Why it failed" landmark={false}>
		<p class="why"><StatusIcon name={fixed ? 'ok' : 'error'} /> <span>{fixed ? 'Fixed: the limit is now 1 GB and the app runs.' : 'The app stopped because it reached its 512 MB memory limit.'}</span></p>
		<div class="actions">
			{#if !fixed}<button type="button" class="primary" onclick={raise}>Raise the limit to 1 GB</button>{/if}
			<button type="button" onclick={ask}>Ask your AI</button>
		</div>
		<p class="said" role="status">{copied}</p>
		{#if asked}
			<figure>
				<figcaption>The question, without any log text or secret</figcaption>
				<blockquote>{QUESTION}</blockquote>
			</figure>
		{/if}
	</Card>
</div>

<div class="duo">
	<Card id="steps" title="Steps" landmark={false}>
		<ul class="list" role="list">
			<li><StatusIcon name="ok" /> <span>Code fetched</span><span class="t">2 s</span></li>
			<li><StatusIcon name="ok" /> <span>Image built</span><span class="t">28 s</span></li>
			<li><StatusIcon name={fixed ? 'ok' : 'error'} /> <span>Start and health check</span><span class="t">12 s</span></li>
		</ul>
	</Card>
	<Card id="end" title="End of the log" landmark={false}>
		<pre class="codeblock"><code>14:02:44 Listening on port 3000
14:02:50 Loading the product catalogue
14:02:52 Killed (exit code 137)</code></pre>
	</Card>
</div>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.why {
		display: flex;
		gap: 0.625rem;
		margin: 0;
		font-size: 1.0625rem;
		font-weight: 600;
	}
	.why :global(.status-icon) {
		margin-top: 0.3rem;
	}
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0.75rem 0 0;
		color: var(--muted);
	}
	figure {
		margin: 0.75rem 0 0;
		max-width: 46rem;
	}
	figcaption {
		margin: 0 0 0.375rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	blockquote {
		margin: 0;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.list li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		gap: 0.625rem;
		padding: 0.375rem 0;
	}
	.t {
		color: var(--faint);
	}
	pre {
		margin: 0;
		white-space: pre-wrap;
	}
</style>
