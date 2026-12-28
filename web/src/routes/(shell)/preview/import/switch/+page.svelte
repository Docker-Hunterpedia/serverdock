<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { OUTSIDE, type Group } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../../lib/preview/import/Note.svelte';
	import Way from '../../../../../lib/preview/import/Way.svelte';
	import { allCopied, allSwitched, appsOf, chosenApps, chosenDomains, chosenGroups, move, onDock, product, save, served, servesOutside, switchedCount } from '../../../../../lib/preview/import/move.svelte';

	const here = $derived(move.where === 'here');
	const next = $derived(chosenGroups().find((g) => !onDock(g.id)));
	// Another server: nothing else is switched while a domain still waits for its DNS change.
	const waiting = $derived(chosenGroups().find((g) => move.switched[g.id] && !onDock(g.id)));
	const domainsIn = (g: Group) => appsOf(g.id).flatMap((a) => a.domains);
	const running = (g: Group) => appsOf(g.id).some((a) => a.running);
	let risk: RiskDialog | undefined = $state();
	let runner: RunDialog | undefined = $state();
	let note: { tone: 'ok' | 'error'; title: string; text: string } | undefined = $state();

	async function doSwitch(g: Group) {
		const domains = domainsIn(g);
		const list = domains.join(', ');
		const many = appsOf(g.id).length > 1 || g.id === 'blog' || g.id === 'crm';
		const old = many ? 'The old apps stop' : 'The old app stops';
		const first = running(g) ? `${old}, the last data is copied` : 'The last data is copied';
		const ok = await risk?.ask({
			title: `Switch ${g.name} to ServerDock on ${here ? 'this server' : 'the new server'}?`,
			happens: here
				? `${first}, ${domains.length ? `${list} ${domains.length > 1 ? 'go' : 'goes'} to ServerDock, and it is checked` : 'and the new app is checked'}. Short stop: ${g.stop}.`
				: `${first} and the new app is checked.${domains.length ? ` Then you change DNS for ${list}. Until you do, ${domains.length > 1 ? 'these domains do' : 'this domain does'} not answer.` : ''} Short stop: ${g.stop}${domains.length ? ', plus the time until DNS changes' : ''}.`,
			keeps: `The old app and its data are kept, only stopped. If the check fails, everything goes back by itself.`,
			confirm: `Switch ${g.name}`
		});
		if (!ok) return;
		note = undefined;
		runner?.run({
			title: `Switching ${g.name}`,
			steps: ['Stop the old app and its schedules', 'Copy the last data', domains.length && here ? 'Send the domain to ServerDock' : 'Start the new app', 'Check the new app', 'Keep the old app stopped'],
			done: here || !domains.length ? `${g.name} runs on ServerDock. ${domains.length ? `${list} answered the check.` : 'It passed the check.'}` : `The new app passed the check. Now change DNS for ${list}.`,
			failed: `The check failed: ${here ? (domains[0] ?? g.name) : 'the new app'} answered 502. ${here ? `${product()} serves it again and the old app is started.` : 'The old app is started again. DNS was not changed.'} ${g.name} is not switched.`,
			onDone: () => {
				move.switched[g.id] = true;
				save();
				note = here || !domains.length ? { tone: 'ok', title: `${g.name} was switched`, text: 'Open it and check that all is well. Go back stays possible.' } : { tone: 'ok', title: `${g.name} is ready for its domain`, text: `Change DNS for ${list} below. Until then it does not answer.` };
			},
			onFail: () => {
				note = {
					tone: 'error',
					title: `${g.name} was not switched: it went back by itself`,
					text: here ? `The new app answered 502. ${product()} serves ${domains.length ? list : 'the old app'} again. Read its log on Copy and test, then try again.` : 'The new app answered 502. The old app runs again and DNS was not changed. Read its log on Copy and test, then try again.'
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
		note = undefined;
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

{#if here && !move.handed}
	<div class="stack">
		<Card id="way" title="The way of a visitor">
			<Way moved={switchedCount()} total={chosenApps().length} />
		</Card>
	</div>
{:else if !here}
	<Note title="The switch is a DNS change">
		<p>Press Switch, then move the domain from 198.51.100.7 (old server) to 203.0.113.10 (this server). Lower its TTL a day before, so the change is quick.</p>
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
						<p><code>{d}</code> <span>{#if !here && move.switched[g.id] && !move.dns[d]}<b>no answer</b> until DNS changes{:else}served by <b>{served(d, g.id) ? 'ServerDock' : product()}</b>{/if}</span></p>
					{:else}
						<p><span>No domain. Runs in <b>{move.switched[g.id] ? 'ServerDock' : product()}</b></span></p>
					{/each}
				</div>
				<div class="act">
					{#if move.switched[g.id]}
						<span class="ok"><StatusIcon name={onDock(g.id) ? 'ok' : 'warn'} /> {onDock(g.id) ? 'Switched' : 'Waiting for DNS'}</span>
						<button type="button" onclick={() => goBack(g)}>Go back<span class="sr"> for {g.name}</span></button>
					{:else}
						<button
							type="button"
							class={g.id === next?.id && allCopied() && !waiting ? 'primary' : ''}
							aria-disabled={allCopied() ? undefined : 'true'}
							onclick={() => allCopied() && doSwitch(g)}>Switch<span class="sr"> {g.name}</span></button>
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
										{:else if !move.switched[g.id]}
											<span>Change it after you press Switch</span>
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

	<section class="outside" aria-labelledby="outside-title">
		<h3 id="outside-title">Stays outside</h3>
		<div class="row">
			<div class="what">
				<p><b>{OUTSIDE.id}</b></p>
				<p class="small">
					{#if !here}It stays on the old server. Its domain keeps pointing there.
					{:else if move.handed}{servesOutside() ? 'Runs in its old container. ServerDock serves its domain.' : 'Runs in its old container. Its domain is not served.'}
					{:else if move.outside === 'serve'}No switch. At Finish, ServerDock serves its domain from the old container.
					{:else}No switch. You chose that its domain may stop at Finish.{/if}
				</p>
			</div>
			<div class="who">
				<p><code>{OUTSIDE.domain}</code> <span>{#if here && move.handed}{#if servesOutside()}served by <b>ServerDock</b>{:else}<b>not served</b>{/if}{:else}served by <b>{product()}</b>{/if}</span></p>
			</div>
		</div>
	</section>
</Card>

<p class="foot">Going back starts the old app with its data as it was at the switch. Anything written since is not copied back. {chosenDomains().length} domains are switched here; {OUTSIDE.domain} is not switched.</p>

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
	.outside {
		margin-top: 1rem;
		padding-top: 0.875rem;
		border-top: 1px solid var(--line-2);
	}
	.outside h3 {
		margin: 0 0 0.375rem;
		color: var(--faint);
		font-size: 0.6875rem;
		letter-spacing: 0.09em;
		text-transform: uppercase;
	}
	.outside .row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1.2fr) 12rem;
		align-items: center;
		gap: 0.5rem 1.25rem;
	}
	.outside p {
		margin: 0;
	}
	@media (max-width: 56.24rem) {
		.outside .row {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.foot {
		margin: 1rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
