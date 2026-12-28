<script lang="ts">
	// PREVIEW (phase 3, C1): known security problems in the system packages.
	import { page } from '$app/state';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import Notice from '../../../../../lib/preview/security/Notice.svelte';
	import { SERVERS, fixable, needsRestart, problems, vulns, type Vuln } from '../../../../../lib/preview/security/vulns.svelte';
	import { updates } from '../../../../../lib/preview/updates.svelte';

	const asked = page.url.searchParams.get('show');
	let show = $state<'attacked' | 'fixable' | 'all'>(asked === 'attacked' || asked === 'fixable' ? asked : 'all');
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let detail: Dialog | undefined = $state();
	let open: Vuln | undefined = $state();

	const server = $derived(vulns.server);
	const where = $derived(server === 'local' ? 'this server' : server);
	const unknown = $derived(preview.fail && server === 'web1');
	const all = $derived(unknown ? [] : problems(server));
	const FILTERS = [
		['attacked', 'Used in attacks', (v: Vuln) => !!v.attacked],
		['fixable', 'Fixable now', (v: Vuln) => v.fix === 'update' && !needsRestart(vulns.server, v)],
		['all', 'All', () => true]
	] as const;
	const rows = $derived(all.filter(FILTERS.find((f) => f[0] === show)![2]));
	const n = $derived(unknown ? 0 : fixable(server).length);
	const what = $derived(n === 1 ? '1 security update' : `${n} security updates`);

	async function install() {
		const on = server;
		const names = fixable(on).map((v) => v.pkg);
		const words = what;
		const at = where;
		const restart = names.some((p) => p.startsWith('linux-'));
		const ok = await risk?.ask({
			title: `Install ${words} on ${at}?`,
			happens: restart ? 'The server installs them now. The system kernel is one of them: it needs a restart later, which you choose.' : 'The server installs them now.',
			keeps: 'Your apps keep running while they are installed. Other waiting updates are not installed.',
			lines: names,
			confirm: `Install ${words}`
		});
		if (!ok) return;
		job?.run({
			title: `Installing ${words} on ${at}`,
			steps: ['Reading the package list', 'Downloading', 'Installing', 'Checking the apps'],
			done: restart ? 'Installed. The kernel fix works only after a restart.' : 'Installed. These problems are fixed.',
			failed: 'The update stopped part way, so some packages may be half installed. Open Updates and use Repair.',
			onDone: () => {
				if (on === 'web1') vulns.web1Installed = true;
				else {
					updates.packages = updates.packages.filter((p) => !names.includes(p.name));
					if (restart) updates.restartNeeded = true;
				}
			},
			onFail: () => {
				if (on === 'local') updates.interrupted = true;
			}
		});
	}
	function check() {
		job?.run({
			title: 'Checking for new security problems',
			steps: ['Downloading the Ubuntu security list', 'Downloading the CISA list', 'Comparing with the installed packages'],
			done: 'The lists are up to date.',
			failed: 'The lists could not be downloaded. The page keeps what it had.',
			onDone: () => (vulns.checked = 'Just now')
		});
	}
	function read(v: Vuln) {
		open = v;
		detail?.open();
	}
</script>

<svelte:head><title>Vulnerabilities · ServerDock</title></svelte:head>

{#if preview.fail && server === 'local'}
	<Notice>
		The lists could not be downloaded. This data is <b>9 days old</b>, so newer problems are missing.
		{#snippet action()}<button type="button" onclick={check}>Try again</button>{/snippet}
	</Notice>
{/if}

<div class="tools">
	<div class="pick">
		<label for="server">Server</label>
		<select id="server" bind:value={vulns.server}>{#each SERVERS as [id, label] (id)}<option value={id}>{label}</option>{/each}</select>
	</div>
	{#if !unknown}
		<ul class="chips" role="list" aria-label="Show">
			{#each FILTERS as [id, label, test] (id)}
				<li><button type="button" class="chip" aria-pressed={show === id} onclick={() => (show = id)}>{label} <span class="n">{all.filter(test).length}</span></button></li>
			{/each}
		</ul>
	{/if}
</div>

<div class="stack">
	<Card id="vulns" title="Security problems on {where}" landmark={false}>
		{#snippet actions()}
			{#if n}<button type="button" class="primary" onclick={install}>Install {what}</button>{/if}
		{/snippet}
		{#if unknown}
			<p class="unknown-note"><Badge symbol="?" word="Unknown" tone="dashed" /> No security list was ever downloaded for web1, so ServerDock cannot say whether it has problems.</p>
			<button type="button" onclick={check}>Download the list</button>
		{:else}
			<ResponsiveTable
				caption="Security problems on {where}"
				hideCaption
				cardsWhenTight
				columns={[
					{ key: 'pkg', label: 'Package' },
					{ key: 'what', label: 'Problem' },
					{ key: 'installed', label: 'Installed' },
					{ key: 'fix', label: 'Fix' },
					{ key: 'act', label: 'Details' }
				]}
				{rows}
				rowKey={(v) => v.id}
				rowLabel={(v) => v.pkg}
				empty={preview.fail ? 'Nothing in the old list matches. Newer problems are not known.' : 'Nothing in the list matches.'}
			>
				{#snippet cell(v, key)}
					{#if key === 'pkg'}<code>{v.pkg}</code>
					{:else if key === 'what'}
						<span class="what">
							{#if v.attacked}<Badge icon="error" word="Used in attacks" tone="strong" />{/if}
							<span>{v.what}</span>
							<span class="small">{v.cve} · {v.priority} priority</span>
						</span>
					{:else if key === 'installed'}<code class="ver">{v.installed}</code>
					{:else if key === 'fix'}
						{#if needsRestart(server, v)}<span class="fix"><Badge icon="warn" word="Needs a restart" /><a class="button" href="/servers/local/updates">Open Updates</a></span>
						{:else if v.fix === 'update'}<span class="fix">A waiting update fixes it<a class="button" href="/servers/{server}/updates">Show updates<span class="sr"> for {v.pkg}</span></a></span>
						{:else if v.fix === 'pro'}Fix needs Ubuntu Pro
						{:else}No fix yet{/if}
					{:else}<button type="button" onclick={() => read(v)}>Details<span class="sr"> of {v.cve}</span></button>{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}
	</Card>
</div>

<div class="source">
	<p>Problems come from Ubuntu’s security list and CISA’s list of those used in attacks. ServerDock downloads the lists; only the system’s release name (Ubuntu 24.04) leaves the server. Last read: {unknown ? 'never for web1' : preview.fail ? '19 December' : vulns.checked}.</p>
	<button type="button" onclick={check}>Check now</button>
</div>

<Dialog bind:this={detail} title={open ? `${open.cve} in ${open.pkg}` : ''} headingFirst>
	{#if open}
		<p>{open.what}</p>
		<dl class="facts">
			<dt>Server</dt><dd>{where}</dd>
			<dt>Ubuntu’s priority</dt><dd>{open.priority}</dd>
			<dt>Used in attacks</dt><dd>{open.attacked ? `Yes, on CISA’s list since ${open.attacked}` : 'Not on CISA’s list'}</dd>
			<dt>Installed</dt><dd><code>{open.installed}</code></dd>
			<dt>Fixed in</dt><dd>{#if open.fix === 'update'}<code>{open.fixed}</code>{:else if open.fix === 'pro'}A version that needs Ubuntu Pro{:else}No fixed version yet{/if}</dd>
		</dl>
		<p class="note">
			{#if needsRestart(server, open)}The new version is installed. Restart the server to start using it.
			{:else if open.fix === 'update'}The fix is among the waiting updates.
			{:else if open.fix === 'pro'}Ubuntu Pro is Canonical’s subscription, free for a few machines. ServerDock does not turn it on for you.
			{:else}Ubuntu has not released a fix. ServerDock shows it here when one is out.{/if}
		</p>
		<div class="actions end"><button type="button" onclick={() => detail?.close()}>Close</button></div>
	{/if}
</Dialog>
<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.tools {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	.pick {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.pick select {
		min-height: var(--target);
		padding: 0 0.625rem;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		background: var(--surface);
		color: var(--text);
		font: inherit;
	}
	.what {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 0.125rem;
		font-weight: 400;
	}
	.fix {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 0.125rem;
	}
	.ver {
		font-size: 0.8125rem;
	}
	.source {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem 1.5rem;
		color: var(--muted);
	}
	.source p {
		flex: 1 1 20rem;
		margin: 0;
	}
	.facts {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 0.25rem 1rem;
		margin: 0 0 1rem;
	}
	.facts dt {
		color: var(--muted);
	}
	.facts dd {
		margin: 0;
	}
	.end {
		justify-content: flex-end;
	}
</style>
