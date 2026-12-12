<script lang="ts">
	// Settings home (plan 0027 D1, D5): grouped cards, each with a live status line from one session-only read,
	// settings.summary. It runs on load and on Refresh: no polling. A section the server could not read says "Status
	// unavailable" and its card is still a working link.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount } from 'svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import SettingsCard from '../../../lib/SettingsCard.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../lib/api';
	import { GROUPS, statusOf, worst, type Summary } from '../../../lib/settings';

	let summary: Summary | undefined = $state();
	let failed = $state(false);
	let loading = $state(true);
	let ctrl: AbortController | undefined;

	async function load() {
		ctrl?.abort();
		ctrl = new AbortController();
		loading = true;
		failed = false;
		try {
			summary = await runAction<Summary>('settings.summary', {}, ctrl.signal);
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			failed = true; // every card then says "Status unavailable" and stays a link
		} finally {
			loading = false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());
	const strip = $derived(worst(summary));
</script>

<svelte:head>
	<title>Settings · ServerDock</title>
</svelte:head>
<PageHeading>Settings</PageHeading>
<p class="lede">How you sign in, how the panel is reached, where apps come from, and how ServerDock keeps itself backed up and tidy.</p>
<div class="bar">
	<button type="button" onclick={() => void load()} aria-disabled={loading ? 'true' : undefined}>Refresh status</button>
	<span role="status" class="hint">{loading ? 'Reading the status…' : failed ? 'The status could not be read. The cards still open.' : ''}</span>
</div>
{#if strip}
	<div class="attn" role="note" class:err={strip.status.tone === 'error'}>
		<StatusIcon name={strip.status.icon} />
		<p><b>Needs action:</b> {strip.card.title}. {strip.status.text}. <a href={strip.card.href}>Open {strip.card.title}</a></p>
	</div>
{/if}
{#each GROUPS as g (g.id)}
	<section class="sgroup" aria-labelledby="sg-{g.id}">
		<h2 id="sg-{g.id}">{g.title}</h2>
		<ul class="scards" role="list">
			{#each g.cards as c (c.key)}
				<li><SettingsCard title={c.title} href={c.href} blurb={c.blurb} icon={c.icon} status={statusOf(c.key, summary)} /></li>
			{/each}
		</ul>
	</section>
{/each}

<style>
	.lede {
		margin: 0.125rem 0 0.75rem;
		max-width: 72ch;
		color: var(--muted);
	}
	.bar {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		align-items: center;
	}
	.attn {
		display: flex;
		gap: 0.625rem;
		align-items: flex-start;
		margin-top: 1rem;
		padding: 0.75rem 0.875rem;
		background: var(--surface);
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.attn.err {
		border-color: var(--red);
	}
	.attn p {
		margin: 0;
	}
	.attn :global(.status-icon) {
		margin-top: 0.2rem;
	}
	/* A plain group, not a card: the global ".setmain > section" box does not apply here (mockup 01). */
	:global(.setmain) > section.sgroup {
		margin: 1.5rem 0 0;
		padding: 0;
		background: none;
		border: 0;
		border-radius: 0;
	}
	.sgroup h2 {
		margin: 0 0 0.625rem;
		font-size: 0.8125rem;
		color: var(--muted);
	}
	.scards {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.75rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	@media (min-width: 56.25rem) {
		.scards {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}
	@media (min-width: 68.75rem) {
		.scards {
			grid-template-columns: repeat(3, minmax(0, 1fr));
		}
	}
</style>
