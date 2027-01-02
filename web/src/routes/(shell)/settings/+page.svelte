<script lang="ts">
	import RefreshButton from '../../../lib/RefreshButton.svelte';
	// Settings home (plan 0027 D1, D5): grouped cards, each with a live status line from one session-only read,
	// settings.summary. It runs on load and on Refresh: no polling. A section the server could not read says "Status
	// unavailable" and its card is still a working link.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount } from 'svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import SettingsCard from '../../../lib/SettingsCard.svelte';
	import StatusIcon from '../../../lib/StatusIcon.svelte';
	import { ApiError, runAction, signedOutReason } from '../../../lib/api';
	import { closed, isAdmin } from '../../../lib/me.svelte';
	import { GROUPS, statusOf, worst, type Summary } from '../../../lib/settings';

	// A member has the cards of their own account, without status lines: the summary is an administrator's read.
	const admin = isAdmin();
	const groups = GROUPS.map((g) => ({ ...g, cards: g.cards.filter((c) => !closed(c.href)) })).filter((g) => g.cards.length > 0);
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
	onMount(() => void (admin && load()));
	onDestroy(() => ctrl?.abort());
	const strip = $derived(worst(summary));
	let query = $state('');
	const q = $derived(query.trim().toLowerCase());
	const shown = $derived(groups.map((g) => ({ ...g, cards: g.cards.filter((c) => `${c.title} ${c.blurb}`.toLowerCase().includes(q)) })).filter((g) => g.cards.length > 0));
</script>

<svelte:head>
	<title>Settings · ServerDock</title>
</svelte:head>
<div class="head">
	<div>
		<PageHeading>Settings</PageHeading>
		<p class="sub" role="status">{!admin ? 'Your account. The settings of the panel and the server need an administrator.' : loading ? 'Reading the status…' : failed ? 'The status could not be read. The cards still open.' : 'Everything about this panel, its server and your account'}</p>
	</div>
	{#if admin}<div class="actions"><RefreshButton onclick={() => void load()} busy={loading} label="Refresh status" /></div>{/if}
</div>
{#if strip}
	<div class={['attn', { err: strip.status.tone === 'error' }]} role="note">
		<StatusIcon name={strip.status.icon} />
		<p><b>Needs action:</b> {strip.card.title}. {strip.status.text}. <a href={strip.card.href}>Open {strip.card.title}</a></p>
	</div>
{/if}
<div class="find field">
	<label class="sr" for="set-q">Search settings</label>
	<input id="set-q" type="search" placeholder="Search settings" bind:value={query} autocomplete="off" spellcheck="false" />
	<p role="status">{shown.length === 0 ? 'No setting matches.' : ''}</p>
</div>
{#each shown as g (g.id)}
	<section class="sgroup" aria-labelledby="sg-{g.id}">
		<h2 id="sg-{g.id}">{g.title}</h2>
		<ul class="scards" role="list">
			{#each g.cards as c (c.key)}
				<li><SettingsCard title={c.title} href={c.href} blurb={c.blurb} icon={c.icon} status={admin ? statusOf(c.key, summary) : undefined} /></li>
			{/each}
		</ul>
	</section>
{/each}

<style>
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
	.find.field input {
		width: 100%;
		max-width: 22rem;
	}
	.find p {
		margin: 0;
		color: var(--muted);
	}
	.find p:not(:empty) {
		margin-top: 0.75rem;
	}
	/* A plain group, not a card: the global ".setmain > section" box does not apply here (mockup 01). */
	:global(.setmain) > section.sgroup {
		margin: 1rem 0 0;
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
	@media (max-width: 56.24rem) {
		.sgroup h2 {
			margin-bottom: 0.5rem;
		}
		:global(.setmain) > section.sgroup {
			margin-top: 1.5rem;
		}
		.scards {
			gap: 0;
			overflow: hidden;
			border: 1px solid var(--line);
			border-radius: 0.75rem;
		}
		.scards li + li {
			border-top: 1px solid var(--line);
		}
		.scards :global(a:focus-visible) {
			outline-offset: -3px;
		}
		.find.field {
			margin-bottom: 0;
		}
		.find.field input {
			max-width: none;
		}
	}
	@media (min-width: 68.75rem) {
		.scards {
			grid-template-columns: repeat(3, minmax(0, 1fr));
		}
	}
</style>
