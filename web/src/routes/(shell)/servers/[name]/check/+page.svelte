<script lang="ts">
	// PREVIEW (phase 3, S4): "Check everything", with Fix buttons and the two repairs.
	import { page } from '$app/state';
	import { onDestroy } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { update } from '../../../../../lib/preview/update.svelte';
	import { checks, type Check } from '../../../../../lib/preview/checks.svelte';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let checking = $state(false);
	let timer: ReturnType<typeof setTimeout> | undefined;
	onDestroy(() => clearTimeout(timer));

	// The Version line says what the Update button says.
	$effect(() => {
		const v = checks.groups[0].lines[0];
		if (update.available) return;
		v.state = 'ok';
		v.text = 'ServerDock 0.3.0 is running.';
		v.fix = undefined;
	});

	const lines = $derived(checks.groups.flatMap((g) => g.lines));
	const count = (s: Check['state']) => lines.filter((l) => l.state === s).length;
	const WORD = { ok: 'OK', warn: 'Warning', error: 'Problem', unknown: 'Unknown' };

	function again() {
		if (checking) return;
		checking = true;
		timer = setTimeout(() => {
			checking = false;
			checks.at = 'Just now';
		}, 1800);
	}
	async function fix(c: Check) {
		const f = c.fix!;
		if (f.risky) {
			const ok = await risk?.ask({ title: `Fix “${c.name}” on ${server}?`, happens: f.risky, keeps: 'Volumes and databases are not changed.', confirm: `Fix ${c.name.toLowerCase()}` });
			if (!ok) return;
		}
		job?.run({
			title: `Fixing “${c.name}” on ${server}`,
			steps: [...f.steps, 'Checking again'],
			done: f.after,
			failed: 'The fix did not work. Nothing else was changed.',
			onDone: () => {
				if (c.name === 'Version') update.available = false;
				c.state = 'ok';
				c.text = f.after;
				c.fix = undefined;
			}
		});
	}
	async function repair(kind: 'files' | 'update') {
		const files = kind === 'files';
		const title = files ? 'Repair ServerDock' : 'Repair interrupted system update';
		const ok = await risk?.ask({
			title: `${title} on ${server}?`,
			happens: files ? 'ServerDock compares its files with the signed release and puts back what changed, then restarts.' : 'The server finishes the update that stopped part way.',
			keeps: 'Your apps, their data and your settings stay.',
			confirm: title
		});
		if (!ok) return;
		job?.run({
			title: `${title} on ${server}`,
			steps: files ? ['Downloading the signed release', 'Checking the signature', 'Comparing files', 'Restarting ServerDock'] : ['Reading what was left undone', 'Finishing the packages', 'Checking the apps'],
			done: files ? '2 changed files were put back.' : 'The update is finished and no package is half installed.',
			failed: files ? 'The repair did not finish. No file was changed.' : 'The repair did not finish. The update is still incomplete.'
		});
	}
</script>

<svelte:head><title>Check everything · {server} · ServerDock</title></svelte:head>

<div class="top">
	<div>
		<h2>Check everything</h2>
		<p class="sub" role="status">{checking ? 'Checking…' : `Checked ${checks.at.toLowerCase()}`}</p>
	</div>
	<button type="button" class="primary" onclick={again} aria-disabled={checking ? 'true' : undefined}>Check again</button>
</div>

<dl class="strip">
	<div><dt>Problems</dt><dd><span class="fig" class:bad={count('error') > 0}>{count('error')}</span></dd></div>
	<div><dt>Warnings</dt><dd><span class="fig">{count('warn')}</span></dd></div>
	<div><dt>Unknown</dt><dd><span class="fig">{count('unknown')}</span></dd></div>
	<div><dt>OK</dt><dd><span class="fig">{count('ok')}</span></dd></div>
</dl>

<!-- Columns, not a grid: the cards keep their order and none leaves a hole beside it. -->
<div class="columns" aria-busy={checking}>
	{#each checks.groups as g (g.name)}
		<Card id="check-{g.name}" title={g.name} landmark={false}>
			<ul class="list" role="list">
				{#each g.lines as c (c.name)}
					<li data-state={c.state}>
						<span class="ic">{#if c.state === 'unknown'}<span aria-hidden="true">◌</span>{:else}<StatusIcon name={c.state === 'ok' ? 'ok' : c.state === 'warn' ? 'warn' : 'error'} />{/if}</span>
						<span class="what"><b>{c.name}</b> <span class="word">{WORD[c.state]}</span><span class="text">{c.text}</span></span>
						{#if c.fix}<button type="button" onclick={() => fix(c)}>Fix<span class="sr"> {c.name}</span></button>{/if}
					</li>
				{/each}
			</ul>
		</Card>
	{/each}
	<Card id="repair" title="Repairs" landmark={false}>
		<div class="textrow">
			<p class="note"><b>Repair ServerDock</b><br />Checks its files against the signed release and puts back what changed.</p>
			<button type="button" onclick={() => repair('files')}>Repair ServerDock</button>
		</div>
		<div class="textrow second">
			<p class="note"><b>Repair interrupted system update</b><br />Finishes an update that a restart or a lost connection stopped.</p>
			<button type="button" onclick={() => repair('update')}>Repair update</button>
		</div>
	</Card>
</div>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.top {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1rem;
	}
	.top h2,
	.top .sub {
		margin: 0;
	}
	.columns {
		columns: 25rem 2;
		column-gap: 1.125rem;
	}
	.columns > :global(.panel) {
		margin: 0 0 1.125rem;
		break-inside: avoid;
	}
	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.625rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	li:first-child {
		padding-top: 0;
	}
	li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.ic {
		align-self: start;
		line-height: 1.5;
	}
	.word {
		padding-left: 0.375rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.text {
		display: block;
		color: var(--muted);
	}
	.second {
		margin-top: 0.875rem;
		padding-top: 0.875rem;
		border-top: 1px solid var(--line);
	}
	.textrow .note {
		color: var(--muted);
	}
	.textrow .note b {
		color: var(--text);
	}
</style>
