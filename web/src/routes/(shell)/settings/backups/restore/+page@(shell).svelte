<script lang="ts">
	// PREVIEW (phase 3, S6): restore ServerDock from a backup, with a rehearsal first.
	import { onDestroy, tick } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import GuideLink from '../../../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../../../lib/preview/PreviewNote.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import Steps from '../../../../../lib/preview/Steps.svelte';
	import { BACKUPS, REHEARSAL } from '../../../../../lib/preview/restore';

	let source = $state<'s3' | 'server' | 'upload'>('s3');
	let pick = $state('s3-1');
	let file = $state('');
	let stage = $state<'choose' | 'trying' | 'tried' | 'restored' | 'undone'>('choose');
	let at = $state(0);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let resultBox: HTMLElement | undefined = $state();

	const TRY = ['Fetching the backup', 'Checking it can be read', 'Comparing it with today'];
	const list = $derived(source === 'upload' ? [] : BACKUPS[source]);
	const chosen = $derived(source === 'upload' ? (file ? { when: file, size: '', version: '' } : undefined) : list.find((b) => b.id === pick));

	function choose() {
		stage = 'choose';
		if (source !== 'upload') pick = BACKUPS[source][0].id;
	}
	function tryIt() {
		if (!chosen || stage === 'trying') return;
		stage = 'trying';
		at = 0;
		const next = async () => {
			if (++at < TRY.length) timer = setTimeout(next, 900);
			else {
				stage = 'tried';
				await tick();
				resultBox?.focus();
			}
		};
		timer = setTimeout(next, 900);
	}
	onDestroy(() => clearTimeout(timer));

	async function restore() {
		const when = chosen!.when;
		const ok = await risk?.ask({
			title: 'Restore ServerDock on panel.example.com?',
			happens: `ServerDock goes back to the backup of ${when}. The dashboard is away for about a minute.`,
			keeps: 'Your apps keep running, and their files and databases are not changed.',
			typed: 'panel.example.com',
			confirm: 'Restore ServerDock',
			danger: true
		});
		if (!ok) return;
		job?.run({
			title: 'Restoring ServerDock',
			steps: ['Saving how it is now', 'Restoring the backup', 'Restarting ServerDock', 'Checking'],
			done: 'ServerDock is restored. You can still go back to before the restore.',
			failed: 'The restore did not finish. ServerDock is as it was before, and your apps were not touched.',
			onDone: () => (stage = 'restored')
		});
	}
	async function undo() {
		const ok = await risk?.ask({ title: 'Go back to before the restore?', happens: 'ServerDock returns to how it was just before you restored.', keeps: 'Your apps keep running.', confirm: 'Go back' });
		if (!ok) return;
		job?.run({
			title: 'Going back to before the restore',
			steps: ['Reading the saved state', 'Restoring it', 'Restarting ServerDock'],
			done: 'ServerDock is as it was before the restore.',
			failed: 'Going back did not finish. The restored state stays.',
			onDone: () => (stage = 'undone')
		});
	}
</script>

<svelte:head><title>Restore ServerDock · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/settings">Settings</a> / <a href="/settings/backups">Backups</a></p>
		<PageHeading>Restore ServerDock</PageHeading>
		<p class="sub">Bring back ServerDock’s settings, projects and accounts from a backup.</p>
	</div>
	<div class="actions"><GuideLink /></div>
</div>
<PreviewNote />

{#if stage === 'restored' || stage === 'undone'}
	<Card id="done" title={stage === 'restored' ? 'Restored' : 'Back to before the restore'} landmark={false}>
		<p class="res"><StatusIcon name="ok" /> <span>{stage === 'restored' ? `ServerDock is as it was in the backup of ${chosen?.when}.` : 'ServerDock is as it was before the restore.'}</span></p>
		{#if stage === 'restored'}
			<p class="note">How it was before is kept for 7 days.</p>
			<button type="button" onclick={undo}>Go back to before the restore</button>
		{:else}
			<button type="button" onclick={() => (stage = 'choose')}>Restore again</button>
		{/if}
	</Card>
{:else}
	<div class="duo">
		<Card id="from" title="1. Where is the backup" landmark={false}>
			<fieldset class="plain">
				<legend class="sr">Where is the backup</legend>
				<label class="pickrow"><input type="radio" bind:group={source} value="s3" onchange={choose} /><span><b>S3 storage</b><span class="small">s3.example.com, bucket serverdock-backups</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="server" onchange={choose} /><span><b>This server</b><span class="small">/var/lib/serverdock/backups</span></span></label>
				<label class="pickrow"><input type="radio" bind:group={source} value="upload" onchange={choose} /><span><b>Upload a file</b><span class="small">A backup file you downloaded earlier</span></span></label>
			</fieldset>
		</Card>

		<Card id="which" title="2. Which backup" landmark={false}>
			{#if source === 'upload'}
				<div class="field">
					<label for="file">Backup file</label>
					<input id="file" type="file" onchange={(e) => { file = e.currentTarget.files?.[0]?.name ?? ''; stage = 'choose'; }} />
					<p class="hint">You also need the backup passphrase.</p>
				</div>
			{:else}
				<fieldset class="plain">
					<legend class="sr">Which backup</legend>
					{#each list as b (b.id)}
						<label class="pickrow"><input type="radio" bind:group={pick} value={b.id} onchange={() => (stage = 'choose')} /><span><b>{b.when}</b><span class="small">ServerDock {b.version}, {b.size}</span></span></label>
					{/each}
				</fieldset>
			{/if}
		</Card>
	</div>

	<Card id="try" title="3. Try it first" landmark={false}>
		<div class="textrow">
			<p class="note">A practice run shows what would change and changes nothing.</p>
			<button type="button" class={stage === 'tried' ? '' : 'primary'} onclick={tryIt} aria-disabled={!chosen || stage === 'trying' ? 'true' : undefined}>Try it first</button>
		</div>
		<p class="sr" role="status">{stage === 'trying' ? 'Trying the backup.' : stage === 'tried' ? 'The practice run is done.' : ''}</p>
		{#if stage === 'trying'}<div class="gap"><Steps steps={TRY} {at} /></div>{/if}
		{#if stage === 'tried'}
			<div class="result" tabindex="-1" bind:this={resultBox}>
				<p class="res"><StatusIcon name="ok" /> <span>The backup of {chosen?.when} can be restored.</span></p>
				<div class="three">
					<section>
						<h3>What would change</h3>
						<ul>{#each REHEARSAL.change as c (c)}<li>{c}</li>{/each}</ul>
					</section>
					<section>
						<h3><StatusIcon name="warn" /> Apps that would disappear</h3>
						<ul>{#each REHEARSAL.gone as a (a.name)}<li><b>{a.name}</b><br />{a.why}</li>{/each}</ul>
					</section>
					<section>
						<h3><StatusIcon name="info" /> Apps that would return</h3>
						<ul>{#each REHEARSAL.back as a (a.name)}<li><b>{a.name}</b><br />{a.why}</li>{/each}</ul>
					</section>
				</div>
				<button type="button" class="primary" onclick={restore}>Restore…</button>
			</div>
		{/if}
	</Card>
{/if}

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.plain {
		margin: 0;
		padding: 0;
		border: 0;
		background: none;
	}
	.pickrow {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		padding: 0.625rem 0.75rem;
		margin: 0 0 0.5rem;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		cursor: pointer;
	}
	.pickrow:last-child {
		margin-bottom: 0;
	}
	.pickrow:has(:checked) {
		border-color: var(--text);
		background: var(--surface-soft);
	}
	.pickrow input {
		flex: none;
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
	.pickrow > span {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.gap {
		margin-top: 1rem;
	}
	.result {
		margin-top: 1rem;
		padding-top: 1rem;
		border-top: 1px solid var(--line);
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 0.875rem;
		font-weight: 600;
	}
	.three {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 16rem), 1fr));
		gap: 0.75rem;
		margin: 0 0 1rem;
	}
	.three section {
		padding: 0.75rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
	}
	h3 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		margin: 0 0 0.5rem;
		font-size: 0.875rem;
	}
	ul {
		margin: 0;
		padding-left: 1.125rem;
		color: var(--muted);
	}
	li b {
		color: var(--text);
	}
</style>
