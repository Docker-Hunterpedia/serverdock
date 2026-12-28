<script lang="ts">
	// PREVIEW (phase 3): the server's system updates.
	import { page } from '$app/state';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { securityCount, updates } from '../../../../../lib/preview/updates.svelte';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	const n = $derived(updates.packages.length);
	const what = $derived(n === 1 ? '1 update' : `${n} updates`);

	async function install() {
		const count = n;
		const words = what;
		const ok = await risk?.ask({
			title: `Install ${words} on ${server}?`,
			happens: 'The server installs them now. One of them needs a restart later, which you choose.',
			keeps: 'Your apps keep running while they are installed.',
			confirm: `Install ${words}`
		});
		if (!ok) return;
		job?.run({
			title: `Installing ${words} on ${server}`,
			steps: ['Reading the package list', 'Downloading', 'Installing', 'Checking the apps'],
			done: `${count === 1 ? '1 update is' : `${count} updates are`} installed. A restart is needed to finish.`,
			failed: 'The update stopped part way, so some packages are half installed. Use Repair on this page.',
			onDone: () => {
				updates.packages = [];
				updates.restartNeeded = true;
				updates.history.unshift({ when: 'Today', what: `${words}, installed by you`, ok: true });
			},
			onFail: () => (updates.interrupted = true)
		});
	}
	async function repair() {
		const ok = await risk?.ask({ title: `Repair the interrupted update on ${server}?`, happens: 'The server finishes the update that stopped part way.', keeps: 'Your apps and their data stay.', confirm: 'Repair update' });
		if (!ok) return;
		job?.run({
			title: `Repairing the update on ${server}`,
			steps: ['Reading what was left undone', 'Finishing the packages', 'Checking the apps'],
			done: 'The update is finished and no package is half installed.',
			failed: 'The repair did not finish. The update is still incomplete.',
			onDone: () => (updates.interrupted = false)
		});
	}
	async function restart() {
		const ok = await risk?.ask({ title: `Restart ${server}?`, happens: 'Every app on it stops for 1 to 3 minutes, then starts again.', keeps: 'No file, volume or database is changed.', confirm: `Restart ${server}`, danger: true });
		if (!ok) return;
		job?.run({
			title: `Restarting ${server}`,
			steps: ['Stopping apps cleanly', 'Restarting the server', 'Waiting for it to answer', 'Checking the apps'],
			done: 'The server restarted and every app is running.',
			failed: 'The server has not answered for 10 minutes, so its state is unknown. Open your provider’s console.',
			onDone: () => (updates.restartNeeded = false)
		});
	}
</script>

<svelte:head><title>Updates · {server} · ServerDock</title></svelte:head>

{#if updates.interrupted}
	<div class="alert err">
		<p><StatusIcon name="error" /> <b>An update was interrupted.</b> Some packages are half installed.</p>
		<button type="button" onclick={repair}>Repair update</button>
	</div>
{/if}
{#if updates.restartNeeded}
	<div class="alert">
		<p><StatusIcon name="warn" /> <b>Restart needed.</b> The new system version starts after a restart.</p>
		<button type="button" onclick={restart}>Restart server</button>
	</div>
{/if}

<div class="stack">
	<Card id="pending" title="Waiting updates" landmark={false}>
		{#snippet actions()}
			{#if n}<button type="button" class="primary" onclick={install}>Install {what}</button>{/if}
		{/snippet}
		{#if n}
			<p class="note">{securityCount()} of them fix security problems.</p>
		{/if}
		<ResponsiveTable
			caption="Waiting updates"
			hideCaption
			columns={[
				{ key: 'name', label: 'Package' },
				{ key: 'kind', label: 'Kind' },
				{ key: 'from', label: 'Installed' },
				{ key: 'to', label: 'New' }
			]}
			rows={updates.packages}
			rowKey={(p) => p.name}
			rowLabel={(p) => p.name}
			empty="Everything is up to date."
		>
			{#snippet cell(p, key)}
				{#if key === 'name'}<code>{p.name}</code>
				{:else if key === 'kind'}{#if p.security}<Badge icon="high" word="Security" />{:else}Other{/if}
				{:else}<code class="ver">{key === 'from' ? p.from : p.to}</code>{/if}
			{/snippet}
		</ResponsiveTable>
	</Card>
</div>

<Card id="history" title="History" landmark={false}>
	<ul class="hist" role="list">
		{#each updates.history as h, i (i)}
			<li><StatusIcon name={h.ok ? 'ok' : 'warn'} /><span>{h.what}</span><span class="when">{h.when}</span></li>
		{/each}
	</ul>
</Card>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.ver {
		font-size: 0.8125rem;
		white-space: nowrap;
	}
	.alert {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.alert.err {
		border-color: var(--red);
	}
	.alert p {
		margin: 0;
	}
	.hist {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.hist li {
		display: grid;
		grid-template-columns: 1rem minmax(0, 1fr) auto;
		gap: 0.625rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.hist li:first-child {
		padding-top: 0;
	}
	.hist li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.when {
		color: var(--faint);
		white-space: nowrap;
	}
</style>
