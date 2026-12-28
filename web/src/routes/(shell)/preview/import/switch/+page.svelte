<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import type { Group } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../../lib/preview/import/Note.svelte';
	import Way from '../../../../../lib/preview/import/Way.svelte';
	import { allCopied, allSwitched, appsOf, chosenApps, chosenDomains, chosenGroups, move, product, save, switchedCount } from '../../../../../lib/preview/import/move.svelte';

	const here = $derived(move.where === 'here');
	const next = $derived(chosenGroups().find((g) => !move.switched[g.id]));
	const domainsIn = (g: Group) => appsOf(g.id).flatMap((a) => a.domains);
	const running = (g: Group) => appsOf(g.id).some((a) => a.running);
	const dnsDone = (g: Group) => domainsIn(g).every((d) => move.dns[d]);
	const at = (g: Group) => (move.switched[g.id] ? 'ServerDock' : product());

	let risk: RiskDialog | undefined = $state();
	let runner: RunDialog | undefined = $state();
	let note: { tone: 'ok' | 'error'; title: string; text: string } | undefined = $state();

	async function doSwitch(g: Group) {
		const domains = domainsIn(g);
		const list = domains.join(', ');
		const ok = await risk?.ask({
			title: `Switch ${g.name} to ServerDock on ${here ? 'this server' : 'the new server'}?`,
			happens: `${running(g) ? 'The old app stops, the last data is copied, ' : 'The last data is copied, '}${domains.length ? `${list} ${here ? 'goes to ServerDock' : 'is checked on the new server'}, and it is checked.` : 'and the new app is checked.'} Short stop: ${g.stop}.`,
			keeps: `The old app and its data are kept, only stopped. If the check fails, everything goes back by itself.`,
			confirm: `Switch ${g.name}`
		});
		if (!ok) return;
		note = undefined;
		runner?.run({
			title: `Switching ${g.name}`,
			steps: ['Stop the old app and its schedules', 'Copy the last data', domains.length ? (here ? 'Send the domain to ServerDock' : 'Wait for the domain to reach the new server') : 'Start the new app', 'Check the new app', 'Keep the old app stopped'],
			done: `${g.name} runs on ServerDock. ${domains.length ? `${list} answered the check.` : 'It passed the check.'}`,
			failed: `The check failed: ${domains[0] ?? g.name} answered 502. ${here ? `${product()} serves it again and the old app is started.` : `The old app is started. Point DNS back to ${'198.51.100.7'} if you changed it.`} ${g.name} is not switched.`,
			onDone: () => {
				move.switched[g.id] = true;
				save();
				note = { tone: 'ok', title: `${g.name} was switched`, text: 'Open it and check that all is well. Go back stays possible.' };
			},
			onFail: () => {
				note = {
					tone: 'error',
					title: `${g.name} was not switched: it went back by itself`,
					text: `The new app answered 502. ${product()} serves ${domains.length ? list : 'the old app'} again. Read its log on Copy and test, then try again.`
				};
			}
		});
	}

	async function goBack(g: Group) {
		const ok = await risk?.ask({
			title: `Go back to ${product()} for ${g.name}?`,
			happens: `The new app stops, the old app starts, and ${domainsIn(g).length ? `${domainsIn(g).join(', ')} ${here ? `is served by ${product()} again` : 'must point to the old server again'}` : 'the work runs there again'}.`,
			keeps: 'The old app has its data as it was at the switch. Anything written since, such as orders or uploads, is not copied back.',
			confirm: `Go back for ${g.name}`,
			danger: true
		});
		if (!ok) return;
		move.switched[g.id] = false;
		move.handed = false;
		for (const d of domainsIn(g)) move.dns[d] = false;
		save();
		note = { tone: 'ok', title: `${g.name} is back in ${product()}`, text: 'The copy stays in ServerDock, stopped. The next switch copies the data again.' };
	}

	const CLOUDFLARE = (d: string) => !d.startsWith('status.');
	function change(d: string) {
		move.dns[d] = true;
		save();
	}
</script>

<svelte:head><title>Switch · ServerDock</title></svelte:head>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={runner} />

<Head step={4} title="Switch" sub="Move one app at a time to ServerDock. Each one can go back." failure>
	{#snippet actions()}
		{#if allSwitched()}<a class="primary" href="/preview/import/finish">Continue to finish</a>{/if}
	{/snippet}
</Head>

{#if !allCopied()}
	<Note tone="warn" title="Copy and test first">
		<p>An app can be switched only after its test copy is ready.</p>
		<div class="actions"><a class="button" href="/preview/import/copy">Go to copy and test</a></div>
	</Note>
{/if}

<div role="status">
	{#if note}<Note tone={note.tone} title={note.title}>{note.text}</Note>{/if}
</div>

{#if here}
	<div class="stack">
		<Card id="way" title="The way of a visitor">
			<Way moved={switchedCount()} total={chosenApps().length} />
		</Card>
	</div>
{:else}
	<Note title="The switch is a DNS change">
		<p>Each domain moves from 198.51.100.7 (old server) to 203.0.113.10 (this server). Lower its TTL a day before, so the change is quick.</p>
	</Note>
{/if}

<Card id="apps" title="Apps: {switchedCount()} of {chosenApps().length} on ServerDock">
	<ul role="list">
		{#each chosenGroups() as g (g.id)}
			{@const domains = domainsIn(g)}
			<li>
				<div class="what">
					<h3>{g.name}</h3>
					<p class="small">Short stop: {g.stop}{g.with ? `. ${g.with}` : ''}</p>
				</div>
				<div class="who">
					{#each domains as d (d)}
						<p><code>{d}</code> <span>served by <b>{at(g)}</b></span></p>
					{:else}
						<p><span>No domain. Runs in <b>{at(g)}</b></span></p>
					{/each}
				</div>
				<div class="act">
					{#if move.switched[g.id]}
						<span class="ok"><StatusIcon name="ok" /> Switched</span>
						<button type="button" onclick={() => goBack(g)}>Go back<span class="sr"> for {g.name}</span></button>
					{:else}
						<button
							type="button"
							class={g.id === next?.id && allCopied() && (here || dnsDone(g)) ? 'primary' : ''}
							aria-disabled={!allCopied() || (!here && !dnsDone(g)) ? 'true' : undefined}
							onclick={() => allCopied() && (here || dnsDone(g)) && doSwitch(g)}>Switch<span class="sr"> {g.name}</span></button>
					{/if}
				</div>
				{#if !here && domains.length}
					<table>
						<caption class="sr">DNS records of {g.name}</caption>
						<thead><tr><th scope="col">Record</th><th scope="col">Change to</th><th scope="col">Now</th></tr></thead>
						<tbody>
							{#each domains as d (d)}
								<tr>
									<th scope="row">A {d}</th>
									<td><code>203.0.113.10</code></td>
									<td>
										{#if move.dns[d]}<span class="ok"><StatusIcon name="ok" /> Changed</span>
										{:else}
											<span class="ok"><StatusIcon name="warn" /> Not changed yet</span>
											{#if CLOUDFLARE(d)}<button type="button" onclick={() => change(d)}><PIcon name="globe" /> Change at Cloudflare<span class="sr"> for {d}</span></button>
											{:else}<button type="button" onclick={() => change(d)}>Check again<span class="sr"> for {d}</span></button><span class="small">Change it at your DNS provider.</span>{/if}
										{/if}
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				{/if}
			</li>
		{/each}
	</ul>
</Card>

<p class="foot">Going back starts the old app with its data as it was at the switch. Anything written since is not copied back. {chosenDomains().length} domains are part of this move.</p>

<style>
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1.2fr) 12rem;
		align-items: center;
		gap: 0.5rem 1.25rem;
		padding: 0.875rem 0;
		border-bottom: 1px solid var(--line);
	}
	li:first-child {
		padding-top: 0;
	}
	li:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	h3 {
		margin: 0;
		font-size: 0.9375rem;
		overflow-wrap: anywhere;
	}
	.what .small,
	.who p {
		margin: 0;
	}
	.who {
		font-size: 0.8125rem;
		color: var(--muted);
	}
	.who code {
		color: var(--text);
	}
	.act {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 0.75rem;
	}
	.ok {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 550;
		white-space: nowrap;
	}
	table {
		grid-column: 1 / -1;
		width: 100%;
		font-size: 0.8125rem;
	}
	th,
	td {
		padding: 0.375rem 0.75rem 0.375rem 0;
		text-align: left;
		vertical-align: middle;
		overflow-wrap: anywhere;
	}
	td button {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		margin-left: 0.75rem;
	}
	td .small {
		margin-left: 0.5rem;
		display: inline-block;
	}
	@media (max-width: 56.24rem) {
		li {
			grid-template-columns: minmax(0, 1fr);
		}
		.act {
			justify-content: flex-start;
		}
		thead {
			display: none;
		}
		tr {
			display: block;
			padding: 0.5rem 0;
			border-top: 1px solid var(--line);
		}
		th,
		td {
			display: block;
			border: 0;
			padding: 0.125rem 0;
		}
		td button {
			margin: 0.375rem 0 0;
			display: flex;
		}
		td .small {
			margin: 0.25rem 0 0;
			display: block;
		}
	}
	.foot {
		margin: 1rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
