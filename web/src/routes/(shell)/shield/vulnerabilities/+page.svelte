<script lang="ts">
	import Icon from '../../../../lib/Icon.svelte';
	import { screen } from '../../../../lib/screen.svelte';
	import Line from '../../../../lib/Line.svelte';
	import { reveal } from '../../../../lib/reveal';
	import ActionRow from '../../../../lib/ActionRow.svelte';
	// ShieldDock > Vulnerabilities (plan 0059): the known problems in this server's own packages.
	// An old, missing or unreadable list reads "Unknown", never "no problems". No polling.
	import { onDestroy, onMount, tick } from 'svelte';
	import { me } from '../../../../lib/me.svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { docUrl } from '../../../../lib/site';
	import { absolute } from '../../../../lib/time';
	import { FIX_WORDS, NEXT_STEP, priorityWord, securityCheck, securityList, securitySetDaily, type Finding, type VulnList } from '../../../../lib/security';

	const PAGE = 100;
	let shell: GuardShell | undefined = $state();
	let dialog: ConfirmDialog | undefined = $state();
	let detail: ConfirmDialog | undefined = $state();
	let data: VulnList | undefined = $state();
	let failed = $state(false);
	let busy = $state(false);
	let limit = $state(PAGE);
	let show = $state<'used' | 'fixable' | 'all'>('all');
	let ctrl: AbortController | undefined;

	const v = $derived(data?.vulnerabilities);
	const items = $derived(data?.items ?? []);
	const FILTERS = [
		['used', 'Used in attacks', (f: Finding) => !!f.used],
		['fixable', 'Fixable now', (f: Finding) => f.action === 'update_waiting'],
		['all', 'All', () => true]
	] as const;
	const rows = $derived(items.filter(FILTERS.find((f) => f[0] === show)![2]));
	const where = 'On this server only.';
	// A filter whose facts are not known shows "?" and never 0.
	const notKnown = (id: string) => (id === 'used' && !v?.used_known) || (id === 'fixable' && !v?.updates_known);
	let chosen: Finding | undefined = $state();
	const next = $derived(chosen ? NEXT_STEP[chosen.action] : undefined);

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const r = await securityList(2000, c.signal);
			if (c !== ctrl) return;
			data = r;
			failed = false;
			if (announce) await shell?.say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			failed = true;
			await shell?.fail(e, 'Could not read the list of problems.');
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	async function run(change: () => Promise<unknown>, done: string) {
		if (busy) return;
		busy = true;
		try {
			await change();
			await load();
			await shell?.say(done);
		} catch (e) {
			await load();
			await shell?.fail(e, 'Nothing was changed.', 'the page shows what is saved');
		} finally {
			busy = false;
			await tick();
			// What was said, or the button, may have the focus: only a focus that was lost moves.
			if (document.activeElement === document.body) document.getElementById('vulns-title')?.focus();
		}
	}
	const turnOn = () => run(() => securitySetDaily(true), 'The daily check is on. The first check was queued.');
	const checkNow = () => (v?.checking ? undefined : run(securityCheck, 'A check was queued. Use Refresh to see its result.'));
	async function turnOff() {
		const ok = await dialog?.ask({ title: 'Turn off the daily check?', lines: ['Nothing is downloaded any more, and the downloaded lists and findings are deleted.'], confirm: 'Turn off' });
		if (ok) await run(() => securitySetDaily(false), 'The daily check is off.');
	}
	async function details(f: Finding) {
		chosen = f;
		await detail?.ask({
			title: `${f.id} in ${f.source}`,
			lines: [
				...(f.name ? [`CISA calls it: ${f.name}`] : []),
				f.summary ? `The list says: ${f.summary}` : 'The list has no description.',
				`Priority in the list: ${priorityWord(f.priority)}.`,
				`Used in attacks: ${f.used ? 'yes, it is on CISA’s list' : v?.used_known ? 'not on CISA’s list' : 'unknown'}.`,
				`Installed: ${f.installed}${f.binaries?.length ? ` (${f.binaries.join(', ')})` : ''}.`,
				f.fixed ? `Fixed in: ${f.fixed}. ${FIX_WORDS[f.action]}.` : 'No fixed version yet.'
			],
			confirm: 'Close',
			closeOnly: true
		});
	}
</script>

<svelte:head><title>Vulnerabilities · ShieldDock · ServerDock</title></svelte:head>

<ConfirmDialog bind:this={dialog} />
<ConfirmDialog bind:this={detail}>
	{#if next}<p><b>What to do:</b> {next.text}{#if next.href}{' '}<a href={next.href}>{next.link}</a>{/if}</p>{/if}
</ConfirmDialog>

<GuardShell bind:this={shell} title="Vulnerabilities" sub="Known security problems in this server's own packages." guide={{ href: docUrl('guides/vulnerabilities/'), about: 'vulnerabilities' }} onrefresh={() => load(true)}>
	{#if me.role === 'member'}
		<p class="note">Only an administrator can see this page.</p>
	{:else if !v}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else if v.state === 'off'}
		<Card id="vulns" title="Turn on the daily check" subpage>
			<p><Badge symbol="?" word="Not checked yet" tone="dashed" /> {where}</p>
			<p>Once a day ServerDock downloads public lists and compares them with what is installed, here on the server. These hosts see this server's address:</p>
			<ul>
				<li><code>security-metadata.canonical.com</code> (Ubuntu) or <code>security-tracker.debian.org</code> (Debian): the release's name is in the file's name.</li>
				<li><code>www.cisa.gov</code>: problems used in attacks.</li>
				<li><code>endoflife.date</code>: end of support dates, once a week.</li>
			</ul>
			<p>No package name, version or host name is sent. A day's download is up to 17 MB.</p>
			<button type="button" class="primary" aria-disabled={busy} onclick={turnOn}>Turn on the daily check</button>
		</Card>
	{:else}
		{#if v.state !== 'ok'}
			<p class="unknown-note" data-testid="unknown"><Badge symbol="?" word="Unknown" tone="dashed" /> {v.reason}{#if v.old}{' '}What is listed below is old{v.read_at ? ` (read ${absolute(v.read_at)})` : ''}.{/if}{#if v.repair}{' '}<a href="/servers/local/check">Repair ServerDock on the server's Check page</a>.{/if}</p>
		{:else if v.reason}
			<p class="note">{v.reason}</p>
		{/if}
		{#each v.source_errors ?? [] as line (line)}<p class="note" data-testid="source-error">{line}</p>{/each}
		<Card id="vulns" title={screen.wide ? 'Security problems on this server' : 'Security problems'} subpage>
			{#snippet actions()}
				{#if v.pending && v.counts?.fixable}<a class="button primary" href="/servers/local/updates">See {v.pending} waiting {v.pending === 1 ? 'update' : 'updates'}</a>{/if}
				<button type="button" class={{ 'icon-only': !screen.wide }} title={screen.wide ? undefined : 'Check now'} aria-disabled={busy || v.checking} onclick={checkNow}>{#if screen.wide}Check now{:else}<Icon name="refresh" /><span class="sr">Check now</span>{/if}</button>
			{/snippet}
			<p class="note">{where}{#if v.pending && v.counts?.fixable}{' '}{v.counts.fixable} of the waiting updates {v.counts.fixable === 1 ? 'fixes' : 'fix'} a listed problem.{/if}{#if v.checking}{' '}A check is running. Press Refresh in a minute.{/if}{#if !v.updates_known}{' '}Which fixes are waiting is not known: <a href="/servers/local/updates">check for updates</a>.{/if}{#if !v.used_known}{' '}Used in attacks: unknown.{/if}</p>
			{#if items.length}
				<ul class="chips" role="list" aria-label="Show" {@attach reveal}>
					{#each FILTERS as [id, label, test] (id)}
						<li><button type="button" class="chip" aria-pressed={show === id} onclick={() => ((show = id), (limit = PAGE))}>{label} {#if notKnown(id)}<span class="n" aria-hidden="true">?</span><span class="sr">unknown</span>{:else}<span class="n">{items.filter(test).length}</span>{/if}</button></li>
					{/each}
				</ul>
			{/if}
			<ResponsiveTable
				caption="Security problems on this server"
				hideCaption
				cardsWhenTight
				columns={[
					{ key: 'pkg', label: 'Package' },
					{ key: 'what', label: 'Problem', phone: 'row' },
					{ key: 'installed', label: 'Installed', phone: 'row' },
					{ key: 'fix', label: 'Fix', phone: 'row' },
					{ key: 'act', label: 'Details', phone: 'action' }
				]}
				rows={rows.slice(0, limit)}
				rowKey={(f) => `${f.id} ${f.source}`}
				rowLabel={(f) => `${f.source} ${f.id}`}
				empty={notKnown(show) ? 'This is not known, so none can be listed.' : v.state === 'ok' && show === 'all' ? `No known problems in ${v.packages} packages; ${v.not_checked_count ?? 0} not checked.` : v.state === 'ok' ? 'Nothing in the list matches.' : 'Nothing to show. That does not mean there are no problems.'}
			>
				{#snippet phone(f)}
					<Line facts={[f.id, priorityWord(f.priority).toLowerCase(), f.installed]}>
						{#snippet name()}<button type="button" onclick={() => details(f)}><code>{f.source}</code><span class="sr">: details of {f.id}</span></button>{/snippet}
						{#snippet badge()}{#if f.used}<Badge icon="error" word="Used in attacks" tone="strong" />{:else if f.action === 'restart'}<Badge icon="warn" word="Needs a restart" />{:else if f.action === 'not_waiting'}<Badge symbol="○" word="No fix yet" tone="dashed" />{/if}{/snippet}
						{#snippet note()}
							{#if f.action === 'restart' || f.action === 'not_waiting'}{#if f.used}{f.action === 'restart' ? 'Needs a restart. ' : 'No fix yet. '}{/if}<a href={NEXT_STEP[f.action].href}>{NEXT_STEP[f.action].link}<span class="sr"> for {f.id} in {f.source}</span></a>{:else}{FIX_WORDS[f.action]}{/if}
						{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(f, key)}
					{#if key === 'pkg'}<code class="pkg">{f.source}</code>
					{:else if key === 'what'}
						<span>{#if f.used}<Badge icon="error" word="Used in attacks" tone="strong" />{' '}{/if}<span class="id">{f.id}</span> <span class="small">Priority: {priorityWord(f.priority).toLowerCase()}</span></span>
					{:else if key === 'installed'}<code>{f.installed}</code>
					{:else if key === 'fix'}
						<span>
							{#if f.action === 'restart'}<Badge icon="warn" word="Needs a restart" />{:else}{FIX_WORDS[f.action]}{/if}
							{#if f.action === 'restart' || f.action === 'not_waiting'}{' '}<a class="small" href={NEXT_STEP[f.action].href}>{NEXT_STEP[f.action].link}<span class="sr"> for {f.id} in {f.source}</span></a>{/if}
						</span>
					{:else}<button type="button" onclick={() => details(f)}>Details<span class="sr"> of {f.id} in {f.source}</span></button>{/if}
				{/snippet}
			</ResponsiveTable>
			{#if rows.length > limit}<button type="button" onclick={() => (limit += PAGE)}>Show more ({rows.length - limit} left)</button>{/if}
			{#if data?.more}<p class="note">{data.more} less urgent problems are not listed.</p>{/if}
			{#if v.not_checked_count}<p class="note">Not checked: {v.not_checked_count} (from other repositories, or a kernel that is not your distribution's): {v.not_checked?.join(', ')}{v.not_checked_count > (v.not_checked?.length ?? 0) ? ', …' : ''}.</p>{/if}
			{#if v.other_unknown}<p class="note">Packages from other repositories could not be told apart.</p>{/if}
			<ActionRow name="Daily check">
				Problems come from the distribution's security list and CISA's list of those used in attacks. {v.list_date ? `The list in use is from ${absolute(v.list_date)}.` : ''} Turning the check off deletes the lists and what was found.
				{#snippet action()}<button type="button" aria-disabled={busy} onclick={turnOff}>Turn off the daily check</button>{/snippet}
			</ActionRow>
		</Card>
	{/if}
</GuardShell>

<style>
	.chips {
		margin-bottom: 0.75rem;
	}
	/* Room for a usual name: "openssl" must not break before its last letter. */
	.pkg {
		display: inline-block;
		min-width: 12ch;
	}
	.id {
		white-space: nowrap;
	}
	/* In a card it may break when large text leaves it no room; a table column keeps it whole. */
	:global(.cards) .id {
		display: inline-block;
		white-space: normal;
	}
	/* Large text on a narrow screen: "Check now" goes under the link. The width is in rem, so usual text keeps its row. */
	:global(.panel:has(#vulns-title)) {
		container-type: inline-size;
	}
	@container (max-width: 15rem) {
		:global(#vulns-title + .panel-actions) {
			flex-wrap: wrap;
		}
	}
</style>
