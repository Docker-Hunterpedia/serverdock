<script lang="ts">
	// PREVIEW (phase 3, S3): the server's journal.
	import { page } from '$app/state';
	import { onDestroy, tick } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { LINES, NEW_LINES, SOURCES, type Line } from '../../../../../lib/preview/logs';
	import { units } from '../../../../../lib/preview/services.svelte';

	const name = $derived(page.params.name ?? 'local');
	const asked = page.url.searchParams.get('unit');
	let source = $state(asked ? 'unit' : 'serverdock');
	let unit = $state(asked ?? 'certbot.timer');
	let range = $state('1 hour');
	let level = $state('all');
	let query = $state('');
	let follow = $state(false);
	let extra: Line[] = $state([]);
	let box: HTMLElement | undefined = $state();
	let timer: ReturnType<typeof setInterval> | undefined;

	const all = $derived([...(LINES[source === 'unit' ? unit : source] ?? LINES.other), ...extra]);
	const rows = $derived(all.filter((l) => (level === 'all' || l.level === 'error' || (level === 'warn' && l.level === 'warn')) && l.text.toLowerCase().includes(query.trim().toLowerCase())));
	const older = $derived(range === '7 days');

	function toggle() {
		follow = !follow;
		clearInterval(timer);
		if (!follow) return;
		let i = 0;
		timer = setInterval(async () => {
			extra = [...extra, NEW_LINES[i++ % NEW_LINES.length]].slice(-20);
			await tick();
			box?.scrollTo({ top: box.scrollHeight });
		}, 1500);
	}
	onDestroy(() => clearInterval(timer));
	$effect(() => {
		void source;
		void unit;
		extra = [];
	});

	function download() {
		const url = URL.createObjectURL(new Blob([rows.map((l) => `${l.time} ${l.level} ${l.text}`).join('\n') + '\n'], { type: 'text/plain' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = `${name}-${source === 'unit' ? unit : source}.log`;
		a.click();
		URL.revokeObjectURL(url);
	}
	const clear = () => {
		query = '';
		level = 'all';
	};
	const WORD = { info: 'Info', warn: 'Warning', error: 'Error' };
</script>

<svelte:head><title>Logs · {name} · ServerDock</title></svelte:head>

<div class="filters">
	<label><span>Source</span><select bind:value={source}>{#each SOURCES as s (s.id)}<option value={s.id}>{s.label}</option>{/each}</select></label>
	{#if source === 'unit'}<label><span>Service</span><select bind:value={unit}>{#each units.list as u (u.unit)}<option value={u.unit}>{u.unit}</option>{/each}</select></label>{/if}
	<label><span>Time</span><select bind:value={range}><option value="15 minutes">Last 15 minutes</option><option value="1 hour">Last hour</option><option value="24 hours">Last 24 hours</option><option value="7 days">Last 7 days</option></select></label>
	<label><span>Level</span><select bind:value={level}><option value="all">All lines</option><option value="warn">Warnings and errors</option><option value="error">Errors only</option></select></label>
	<label class="grow"><span>Search</span><input type="search" bind:value={query} autocomplete="off" spellcheck="false" /></label>
</div>

<Card id="journal" title="Log" landmark={false}>
	{#snippet actions()}
		<button type="button" aria-pressed={follow} onclick={toggle}>{follow ? 'Stop following' : 'Follow'}</button>
		<button type="button" onclick={download} disabled={!rows.length}>Download</button>
	{/snippet}
	{#if older}<p class="older"><StatusIcon name="info" /> The server removed older logs to save space; the oldest line kept is from 3 days ago.</p>{/if}
	{#if rows.length}
		<!-- svelte-ignore a11y_no_noninteractive_tabindex (a box that scrolls is reachable with the keyboard) -->
		<ol class="log" role="list" tabindex="0" aria-label="Log lines" bind:this={box}>
			{#each rows as l, i (i)}
				<li data-level={l.level}>
					<span class="t">{l.time}</span>
					<span class="v">{#if l.level !== 'info'}<StatusIcon name={l.level === 'error' ? 'error' : 'warn'} />{/if} {WORD[l.level]}</span>
					<span class="x">{l.text}</span>
				</li>
			{/each}
		</ol>
	{:else}
		<div class="none">
			<p>No lines match in this time.</p>
			<button type="button" onclick={clear}>Clear the filters</button>
		</div>
	{/if}
	<p class="sr" role="status">{follow ? 'Following new lines.' : ''}</p>
</Card>

<style>
	.filters {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	label {
		display: grid;
		gap: 0.25rem;
		min-width: 0;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.grow {
		flex: 1 1 14rem;
	}
	select,
	input {
		width: 100%;
		min-height: var(--target);
		padding: 0.25rem 0.75rem;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		background-color: var(--surface);
		color: var(--text);
		font: inherit;
		font-weight: 400;
	}
	select {
		padding-inline-end: 2.25rem;
	}
	@media (max-width: 56.24rem) {
		.filters label {
			flex: 1 1 9rem;
		}
		.filters .grow {
			flex-basis: 100%;
		}
	}
	.older {
		display: flex;
		gap: 0.5rem;
		margin: 0 0 0.75rem;
		color: var(--muted);
	}
	.log {
		max-height: 30rem;
		overflow-y: auto;
		margin: 0;
		padding: 0.5rem 0;
		list-style: none;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		background: var(--bg);
		font: 0.8125rem/1.6 var(--mono);
	}
	li {
		display: grid;
		grid-template-columns: 5rem 6.5rem minmax(0, 1fr);
		gap: 0 0.75rem;
		padding: 0.125rem 0.875rem;
		overflow-wrap: anywhere;
	}
	li:hover {
		background: var(--surface-soft);
	}
	.t,
	.v {
		color: var(--faint);
	}
	li:not([data-level='info']) .v {
		color: var(--text);
		font-weight: 600;
	}
	@media (max-width: 56.24rem) {
		li {
			grid-template-columns: 5rem minmax(0, 1fr);
			padding-block: 0.375rem;
			border-bottom: 1px solid var(--line);
		}
		.x {
			grid-column: 1 / -1;
		}
	}
	.none {
		padding: 1.5rem;
		border: 1px dashed var(--line-2);
		border-radius: 0.5rem;
		text-align: center;
	}
	.none p {
		margin: 0 0 0.75rem;
		color: var(--muted);
	}
</style>
