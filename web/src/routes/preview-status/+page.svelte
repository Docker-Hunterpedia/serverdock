<script lang="ts">
	// PREVIEW (phase 3, D3): what a visitor sees. No dashboard around it, no internal names or addresses.
	import { page } from '$app/state';
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import PreviewNote from '../../lib/preview/PreviewNote.svelte';
	import Bars from '../../lib/preview/fleet/Bars.svelte';
	import { open, status } from '../../lib/preview/fleet/status.svelte';
	import { seen, uptime } from '../../lib/preview/fleet/uptime.svelte';
	import { preview } from '../../lib/preview/flags.svelte';

	const p = $derived(status.pages.find((x) => x.id === page.url.searchParams.get('page')) ?? status.pages[0]);
	const groups = $derived(
		p.groups
			.map((g) => ({
				name: g.name,
				items: g.items
					.filter((i) => i.show)
					.flatMap((i) => {
						const c = uptime.checks.find((x) => x.id === i.check);
						return c ? [{ label: i.label, address: i.address ? c.address : '', check: seen(c) }] : [];
					})
			}))
			.filter((g) => g.items.length)
	);
	// The failure switch shows an incident as its owner would have written it.
	const current = $derived([
		...(preview.fail ? [{ id: 0, title: 'The web shop is not loading', notes: [{ when: 'Today, 14:12', stage: 'Investigating', text: 'Some visitors see an error. We are looking into it.' }] }] : []),
		...open(p)
	]);
	const past = $derived(p.incidents.filter((i) => i.notes[0].stage === 'Resolved'));
	const all = $derived(groups.flatMap((g) => g.items));
	const down = $derived(all.filter((i) => i.check.state === 'Down').length);
	const unsure = $derived(all.filter((i) => i.check.state === 'Unknown' || i.check.state === 'Paused').length);
	const overall = $derived(
		down ? { icon: 'error' as const, text: down === all.length ? 'Everything is down' : 'Some things are not working' }
		: current.length ? { icon: 'warn' as const, text: 'There is a problem' }
		: unsure ? { icon: 'info' as const, text: 'No known problems. Some states are unknown.' }
		: { icon: 'ok' as const, text: 'Everything is working' }
	);
	const WORD = { Up: 'Working', Down: 'Not working', Paused: 'Unknown', Unknown: 'Unknown' } as const;
</script>

<svelte:head><title>{p.title}</title></svelte:head>

<main>
	<PreviewNote>
		<a href="/preview/fleet/status">Back to the editor</a>
		{#if !p.published}<span>Private: visitors cannot open it yet</span>{/if}
	</PreviewNote>

	<h1 tabindex="-1">{p.title}</h1>
	<p class="overall {overall.icon}"><StatusIcon name={overall.icon} /> {overall.text}</p>

	{#each current as i (i.id)}
		<section class="now" aria-label="Current incident: {i.title}">
			<h2>{i.title}</h2>
			{#each i.notes as n, k (k)}<p><b>{n.stage}</b> <span class="when">{n.when}</span><br />{n.text}</p>{/each}
		</section>
	{/each}

	{#each groups as g (g.name)}
		<section aria-label={g.name}>
			<h2>{g.name}</h2>
			<ul class="box" role="list">
				{#each g.items as item (item.label)}
					{@const s = item.check.state}
					<li>
						<div class="line">
							<span><b>{item.label}</b>{#if item.address}<span class="addr">{item.address}</span>{/if}</span>
							<span class="state">
								{#if s === 'Up'}<StatusIcon name="ok" />{:else if s === 'Down'}<StatusIcon name="error" />{:else}<span aria-hidden="true">?</span>{/if}
								{WORD[s]}
							</span>
						</div>
						<Bars days={item.check.days} label={item.label} />
					</li>
				{/each}
			</ul>
		</section>
	{:else}
		<p class="quiet">Nothing is listed on this page yet.</p>
	{/each}

	{#if p.maintenance.length}
		<section aria-label="Planned maintenance">
			<h2>Planned maintenance</h2>
			<ul class="box" role="list">
				{#each p.maintenance as m (m.id)}<li><b>{m.title}</b><span class="addr">{m.when}</span>{#if m.text}<span>{m.text}</span>{/if}</li>{/each}
			</ul>
		</section>
	{/if}

	<section aria-label="Past incidents">
		<h2>Past incidents</h2>
		{#if past.length}
			<ul class="box" role="list">
				{#each past as i (i.id)}
					<li><b>{i.title}</b>{#each i.notes as n, k (k)}<span class="note-line"><span class="when">{n.when} · {n.stage}</span>{n.text}</span>{/each}</li>
				{/each}
			</ul>
		{:else}
			<p class="quiet">None.</p>
		{/if}
	</section>

	<footer>Powered by ServerDock</footer>
</main>

<style>
	main {
		max-width: 44rem;
		margin: 0 auto;
		padding: 1rem 1rem 2rem;
	}
	h1 {
		margin: 1.5rem 0 1rem;
	}
	h2 {
		margin: 1.75rem 0 0.625rem;
	}
	.overall {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		margin: 0;
		padding: 1rem 1.25rem;
		border: 2px solid var(--ok);
		border-radius: 0.75rem;
		font-size: 1.0625rem;
		font-weight: 600;
	}
	.overall.error {
		border-color: var(--red);
	}
	.overall.warn {
		border-color: var(--amber);
	}
	.overall.info {
		border-color: var(--field);
		border-style: dashed;
	}
	.now {
		margin-top: 1rem;
		padding: 0 1.25rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		background: var(--surface-soft);
	}
	.now h2 {
		margin-top: 1rem;
	}
	.box {
		margin: 0;
		padding: 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.box li {
		padding: 0.875rem 1.25rem;
		border-bottom: 1px solid var(--line);
	}
	.box li:last-child {
		border-bottom: 0;
	}
	.line {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		margin-bottom: 0.5rem;
	}
	.state {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		white-space: nowrap;
	}
	.addr,
	.note-line,
	.box li > span {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.note-line {
		margin-top: 0.375rem;
	}
	.when {
		display: inline-block;
		margin-right: 0.5rem;
		color: var(--faint);
		font-size: 0.8125rem;
	}
	.quiet {
		color: var(--muted);
	}
	footer {
		margin-top: 2.5rem;
		color: var(--faint);
		font-size: 0.8125rem;
		text-align: center;
	}
</style>
