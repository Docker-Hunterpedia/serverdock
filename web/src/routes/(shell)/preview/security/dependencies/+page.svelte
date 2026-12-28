<script lang="ts">
	// PREVIEW (phase 3, C4): the packages inside the apps. Opt-in, app by app.
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { copyText } from '../../../../../lib/copy';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import Notice from '../../../../../lib/preview/security/Notice.svelte';
	import { deps, question, type DepApp } from '../../../../../lib/preview/security/deps.svelte';

	let job: RunDialog | undefined = $state();
	let detail: Dialog | undefined = $state();
	let open: DepApp | undefined = $state();
	let copied = $state('');
	const anyOn = $derived(deps.apps.some((a) => a.on));

	function turnOn(a: DepApp) {
		job?.run({
			title: `Checking ${a.name}`,
			steps: [`Reading ${a.lock} from deploy ${a.deploy}`, 'Sending names and versions to OSV.dev', 'Saving what was found'],
			done: `${a.name} is checked. It is checked again at each deploy and once a day.`,
			failed: 'OSV.dev did not answer, so the check is off and nothing is known about these packages.',
			onDone: () => (a.on = true)
		});
	}
	function show(a: DepApp) {
		open = a;
		copied = '';
		detail?.open();
	}
	async function copy() {
		const ok = await copyText(question(open!));
		copied = ok ? 'Copied. Paste it into your AI tool.' : 'Could not copy. Select the text and copy it yourself.';
	}
	const worst = (a: DepApp) => (['Critical', 'High', 'Medium', 'Low'] as const).find((s) => a.found.some((f) => f.severity === s));
</script>

<svelte:head><title>App dependencies · ServerDock</title></svelte:head>

{#if preview.fail && anyOn}
	<Notice>OSV.dev did not answer today. The results below are from the last deploy that was checked; newer problems are missing.</Notice>
{/if}

<Card id="about" title="How this works" landmark={false}>
	<p>Your apps use packages written by others. ServerDock can check them for known security problems.</p>
	<p>For an app you turn on, the <b>names and versions of its packages</b> are sent to <b>OSV.dev</b>, a public database run by Google. Your code, variables and logs are not sent.</p>
	<p class="note">Off until you turn it on, app by app.</p>
</Card>

<div class="stack apps">
	<Card id="apps" title="Apps" landmark={false}>
		<ResponsiveTable
			caption="Apps and their packages"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'app', label: 'App' },
				{ key: 'lock', label: 'Lock file' },
				{ key: 'found', label: 'Problems found' },
				{ key: 'worst', label: 'Highest severity' },
				{ key: 'at', label: 'Checked at' },
				{ key: 'act', label: 'Actions' }
			]}
			rows={deps.apps}
			rowKey={(a) => a.name}
			rowLabel={(a) => a.name}
			empty="No app is built from Git yet."
		>
			{#snippet cell(a, key)}
				{#if key === 'app'}<b>{a.name}</b>
				{:else if key === 'lock'}{#if a.lock}<code>{a.lock}</code>{:else}None found{/if}
				{:else if key === 'found'}
					{#if !a.on}<Badge symbol="?" word="Unknown" tone="dashed" />
					{:else if a.found.length}{a.found.length}
					{:else}None found{/if}
				{:else if key === 'worst'}
					{#if a.on && worst(a)}<Badge icon={worst(a) === 'Critical' ? 'error' : 'high'} word={worst(a)!} tone={worst(a) === 'Critical' ? 'strong' : 'normal'} />{:else}<span aria-hidden="true">–</span><span class="sr">None</span>{/if}
				{:else if key === 'at'}{a.on ? `Deploy ${a.deploy}` : 'Not checked'}
				{:else if !a.lock}<span class="small">Cannot be checked without a lock file</span>
				{:else if !a.on}<button type="button" onclick={() => turnOn(a)}>Turn on<span class="sr"> for {a.name}</span></button>
				{:else}
					<span class="btns">
						{#if a.found.length}<button type="button" onclick={() => show(a)}>Details<span class="sr"> of {a.name}</span></button>{/if}
						<button type="button" onclick={() => (a.on = false)}>Turn off<span class="sr"> for {a.name}</span></button>
					</span>
				{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>
</div>

<Card id="images" title="Images" landmark={false}>
	<p><Badge symbol="○" word="Not available" tone="dashed" /></p>
	<p class="note">Images are scanned on a build server only, because a scan needs much memory. You have no build server, so what is inside your images is not checked.</p>
	<a class="button" href="/settings/builds">Set up a build server</a>
</Card>

<Dialog bind:this={detail} title={open ? `Problems in ${open.name}` : ''} headingFirst wide>
	{#if open}
		<ul class="found" role="list">
			{#each open.found as f (f.id)}
				<li>
					<p><code>{f.pkg}</code> <Badge icon={f.severity === 'Critical' ? 'error' : 'high'} word={f.severity} /></p>
					<p>{f.what}</p>
					<p class="small">Installed {f.installed} · Fixed in {f.fixed} · {f.id}</p>
				</li>
			{/each}
		</ul>
		<p class="small">This question is what gets copied. It holds package names and versions only: no secrets and no log text.</p>
		<pre class="codeblock"><code>{question(open)}</code></pre>
		<p role="status">{copied}</p>
		<div class="actions end">
			<button type="button" onclick={() => detail?.close()}>Close</button>
			<button type="button" class="primary" onclick={copy}>Copy for your AI</button>
		</div>
	{/if}
</Dialog>
<RunDialog bind:this={job} />

<style>
	.apps {
		margin-top: 1.125rem;
	}
	.btns {
		display: inline-flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.found {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
	}
	.found li {
		padding: 0.75rem 0;
		border-bottom: 1px solid var(--line);
	}
	.found p {
		margin: 0;
	}
	pre {
		white-space: pre-wrap;
	}
	.end {
		justify-content: flex-end;
	}
</style>
