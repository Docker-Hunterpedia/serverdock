<script lang="ts">
	// Who can reach one service, and whether it has internet (plan 0053), on its General tab. The same read and the same
	// rule as the project's Networks page: a "no" is said only when it is true now.
	import { onDestroy, onMount, tick } from 'svelte';
	import Card from '../Card.svelte';
	import { loadErrorMessage } from '../services';
	import { internet, list, readNetworks, type ProjectNetworks } from './networks';
	import { reaches, verdict, type Cell } from './reach';

	let { project, service }: { project: string; service: string } = $props();
	let data: ProjectNetworks | undefined = $state();
	let error: string | null = $state(null);
	const ctrl = new AbortController();
	let reading = $state(false);
	let said = $state('');
	/** again: asked by the button, which stays until the read works. */
	async function load(again = false) {
		if (reading) return;
		reading = true;
		said = '';
		try {
			data = await readNetworks(project, ctrl.signal);
			error = null;
			if (!again) return;
			await tick();
			const heading = document.getElementById('c-reach-title');
			if (heading) heading.tabIndex = -1;
			heading?.focus();
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			error = msg;
			if (again) said = 'Still could not read the networks.';
		} finally {
			reading = false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl.abort());

	const me = $derived(data?.services.find((s) => s.name === service));
	const nets = $derived((data?.networks ?? []).map((n) => ({ shared: n.shared, members: n.members ?? [] })));
	/** The other services of the project, by what may be said about them reaching this one. */
	const others = $derived.by(() => {
		const out: Record<Cell, string[]> = { yes: [], no: [], not_yet: [], not_certain: [] };
		const why = new Set<string>();
		for (const s of data?.services ?? []) {
			if (!me || s.name === service || s.kind === 'static') continue;
			const v = verdict(reaches({ project, service: s.name }, { project, service }, nets), s, me, data?.doubt);
			out[v.cell].push(s.name);
			if (v.why) why.add(v.why);
		}
		return { ...out, why: [...why] };
	});
	const outside = $derived(
		(data?.elsewhere ?? []).filter((m) => reaches(m, { project, service }, nets)).map((m) => `${m.project}/${m.service}`)
	);
</script>

{#if me?.kind !== 'static'}
	<Card landmark={false} id="c-reach" title="Who can reach this app" testid="card-reach">
		{#snippet actions()}<a class="edit" href="/projects/{project}/networks">Networks <span class="sr">of {project}</span></a>{/snippet}
		{#if !data || !me}
			<div class="cardtext">
				<p class="note">{error ? 'Status unknown: could not read the networks.' : data ? 'Status unknown.' : 'Reading the networks…'}</p>
				{#if error}
					<p><button type="button" onclick={() => load(true)} aria-disabled={reading ? 'true' : undefined}>Read the networks again</button></p>
					<p class="note" role="status">{said}</p>
				{/if}
			</div>
		{:else}
			<dl class="kv">
				<dt>From outside</dt>
				<dd>{(me.public ?? []).length ? list(me.public ?? []) : 'Nothing: it has no domain and no public port.'}</dd>
				<dt>Its way to the internet</dt>
				<dd data-testid="reach-internet">{me.kind === 'pooler' ? `Follows ${me.database}` : internet(me)}</dd>
				<dt>Services in {project}</dt>
				<dd data-testid="reach-inside">
					{#if others.yes.length}<span class="sl">{list(others.yes)} at <code>{service}{me.port ? `:${me.port}` : ''}</code></span>{/if}
					{#if others.not_yet.length}<span class="sl">Not yet separated: {list(others.not_yet)}.</span>{/if}
					{#if others.not_certain.length}<span class="sl">Not certain: {list(others.not_certain)}.</span>{/if}
					{#if !others.yes.length && !others.not_yet.length && !others.not_certain.length}{others.no.length ? `None can reach it: ${list(others.no)}.` : 'No other service of the project.'}{:else if others.no.length}<span class="sl">Cannot reach it: {list(others.no)}.</span>{/if}
				</dd>
				<dt>Other projects</dt>
				<dd>
					{#if outside.length}{list(outside)} at <code>{service}.{project}.internal</code>{:else if me.pending}Not yet known: a change is not applied.{:else if data.doubt || me.doubt}Not certain.{:else}None by the settings.{/if}
				</dd>
			</dl>
			<div class="cardtext">
				{#each others.why as w (w)}<p class="hint">{w}</p>{/each}
				{#each me.warnings ?? [] as w (w)}<p class="hint">{w}</p>{/each}
			</div>
		{/if}
	</Card>
{/if}

<style>
	.edit {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-size: 0.875rem;
	}
</style>
