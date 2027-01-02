<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	// ShieldDock > End of support (plan 0059, D8): until when the system, Docker, databases and
	// apps get security fixes. What is not known reads "Unknown", never "Supported".
	import { onDestroy, onMount } from 'svelte';
	import { me } from '../../../../lib/me.svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { docUrl } from '../../../../lib/site';
	import { securityStatus, type SecurityStatus, type Thing } from '../../../../lib/security';

	let shell: GuardShell | undefined = $state();
	let data: SecurityStatus | undefined = $state();
	let failed = $state(false);
	let ctrl: AbortController | undefined;

	const date = (d: string) => new Date(`${d}T00:00:00Z`).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', year: 'numeric', timeZone: 'UTC' });
	const KINDS: Record<string, string> = { system: 'System', docker: 'Docker', database: 'Database', app: 'App' };

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const r = await securityStatus(c.signal);
			if (c !== ctrl) return;
			data = r;
			failed = false;
			if (announce) await shell?.say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			failed = true;
			await shell?.fail(e, 'Could not read the dates.');
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	const what = (t: Thing) => (t.kind === 'database' || t.kind === 'app' ? `${t.project}/${t.name}` : t.name);
	const version = (t: Thing) => (t.kind === 'system' ? '' : [t.kind === 'docker' ? '' : t.product, t.version].filter(Boolean).join(' '));
</script>

<svelte:head><title>End of support · ShieldDock · ServerDock</title></svelte:head>

<GuardShell bind:this={shell} title="End of support" sub="Software past its date gets no more security fixes. It keeps working, but new holes stay open." guide={{ href: docUrl('guides/end-of-support/'), about: 'end of support' }} onrefresh={() => load(true)}>
	{#if me.role === 'member'}
		<p class="note">Only an administrator can see this page.</p>
	{:else if !data}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else}
		{#if data.dates_error}<p class="note">endoflife.date could not be read: {data.dates_error}. The dates below are from {date(data.dates_from)}.</p>{/if}
		<Card id="eos" title="System, Docker, databases and apps" subpage>
			<p class="note">On this server only. Dates from {date(data.dates_from)}.</p>
			<ResponsiveTable
				caption="Support of the software in use"
				hideCaption
				cardsWhenTight
				columns={[
					{ key: 'what', label: 'What' },
					{ key: 'version', label: 'Version', phone: 'row' },
					{ key: 'ends', label: 'Security fixes end on', phone: 'row' },
					{ key: 'state', label: 'State', phone: 'state' }
				]}
				rows={data.end_of_support}
				rowKey={(t) => `${t.kind} ${t.project ?? ''} ${t.name} ${t.product ?? ''}`}
				rowLabel={what}
				empty="Nothing was found."
			>
				{#snippet phone(t)}
					{const when = $derived(t.state === 'unknown' ? t.reason : !t.date ? (t.state === 'ended' ? 'it has ended' : 'no date announced') : t.regular ? `long-term support until ${date(t.date)}` : t.state === 'ended' ? `ended ${date(t.date)}` : `fixes until ${date(t.date)}`)}
					<Line facts={[KINDS[t.kind], version(t), when, t.regular && `regular support ended or ends on ${date(t.regular)}`, !t.regular && t.extended && t.date && 'Ubuntu Pro extends this', t.state === 'supported' && data?.dates_old && `as of ${date(data.dates_from)}`]}>
						{#snippet name()}{what(t)}{/snippet}
						{#snippet badge()}{#if t.state === 'supported'}<Badge icon="ok" word="Supported" />{:else if t.state === 'ending'}<Badge icon="warn" word="Ends soon" />{:else if t.state === 'ended'}<Badge icon="error" word="Ended" tone="strong" />{:else}<Badge symbol="?" word="Unknown" tone="dashed" />{/if}{/snippet}
						{#snippet note()}
							{#if t.state === 'ending' || t.state === 'ended'}
								{#if t.kind === 'system'}Move to a newer release, usually on a new server. <a href={docUrl('guides/moving-apps/')}>How to move apps</a>
								{:else if t.kind === 'database'}<a href="/databases/{t.project}/{t.name}">Upgrade it<span class="sr">: {what(t)}</span></a>
								{:else if t.kind === 'app'}Raise the runtime version in your repository and deploy.
								{:else}<a href="/servers/local/updates">Update Docker</a>{/if}
							{/if}
						{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(t, key)}
					{#if key === 'what'}<span>{what(t)} <span class="small">{KINDS[t.kind]}</span></span>
					{:else if key === 'version'}{version(t) || '–'}
					{:else if key === 'ends'}
						{#if t.state === 'unknown'}{t.reason}
						{:else if !t.date}{t.state === 'ended' ? 'It has ended' : 'No date announced'}
						{:else if t.regular}<span>Long-term support until {date(t.date)} <span class="small">Regular support ended or ends on {date(t.regular)}</span></span>
						{:else}<span>{date(t.date)}{#if t.extended}{' '}<span class="small">Ubuntu Pro extends this</span>{/if}</span>{/if}
					{:else if t.state === 'supported'}<Badge icon="ok" word={data?.dates_old ? `Supported, as of ${date(data.dates_from)}` : 'Supported'} />
					{:else if t.state === 'ending' || t.state === 'ended'}
						<span>
							{#if t.state === 'ending'}<Badge icon="warn" word="Ends soon" />{:else}<Badge icon="error" word="Ended" tone="strong" />{/if}
							<span class="small next">
								{#if t.kind === 'system'}Move to a newer release, usually on a new server. <a href={docUrl('guides/moving-apps/')}>How to move apps</a>
								{:else if t.kind === 'database'}<a href="/databases/{t.project}/{t.name}">Upgrade it<span class="sr">: {what(t)}</span></a>
								{:else if t.kind === 'app'}Raise the runtime version in your repository and deploy.
								{:else}<a href="/servers/local/updates">Update Docker</a>{/if}
							</span>
						</span>
					{:else}<Badge symbol="?" word="Unknown" tone="dashed" />{/if}
				{/snippet}
			</ResponsiveTable>
		</Card>
	{/if}
</GuardShell>

<style>
	.next {
		display: block;
	}
</style>
