<script lang="ts">
	// The terminal in the app's container (plan 0047).
	import Card from '../../../../../../../lib/Card.svelte';
	import TerminalView from '../../../../../../../lib/terminal/TerminalView.svelte';
	import { runAction } from '../../../../../../../lib/api';
	import { useService } from '../../../../../../../lib/servicectx.svelte';

	const ctx = useService();
	let view: TerminalView | undefined = $state();
	/** Asked by a dialog around this page before it closes. */
	export const mayClose = () => view?.mayClose() ?? true;
	const containers = $derived(ctx.service?.instances ?? []);
	let instance = $state('');
	// What can make PostgreSQL restart: said before opening, for as long as the terminal is open and where its end is
	// asked about. Other engines do not restart for it.
	const postgres = $derived(ctx.service?.database_engine === 'postgres');
	const stopFirst = 'Quit what you started before you leave: PostgreSQL usually restarts if a program, psql included, still runs here when the terminal ends.';

	// The page is reused for another app: the chosen container was the one's before.
	$effect(() => {
		void ctx.ref;
		instance = '';
	});

	async function start() {
		const ref = ctx.ref;
		const which = containers.length > 1 ? instance || containers[0].name : '';
		const target = which ? `${ref}, container ${which}` : ref;
		return {
			target: () => target,
			open: () => runAction<{ id: string; attach_key: string; max_seconds: number }>('terminal.open', { service: ref, ...(which ? { instance: which } : {}) })
		};
	}
</script>

<Card id="terminal" title="Terminal" subpage testid="terminal">
	{#if ctx.service?.server && ctx.service.server !== 'local'}
		<p class="note">Terminals work on this server only. This app runs on {ctx.service.server}.</p>
	{:else if ctx.deploys && !ctx.live}
		<p class="note">There is no running container: deploy the app first.</p>
	{:else}
		<TerminalView
			bind:this={view}
			ident={ctx.ref}
			{start}
			keep={postgres ? stopFirst : ''}
			after={postgres ? 'If a program was still running, the database may have restarted.' : ''}
		>
			{#snippet closed(open, opening)}
				<p class="txt">A shell inside the app's container, with the app's own user. ServerDock records that you opened this terminal, not what you type. The shell uses the app's own memory limit. Programs you start in the background end with it. It ends after 15 minutes without typing, and after 1 hour at the latest.</p>
				{#if postgres}<p class="txt">{stopFirst}</p>{/if}
				{#if containers.length > 1}
					<p class="pick">
						<label for="terminal-instance">Container</label>
						<select id="terminal-instance" bind:value={instance}>
							<option value="">{containers[0].name}</option>
							{#each containers.slice(1) as c (c.name)}<option value={c.name}>{c.name}</option>{/each}
						</select>
					</p>
				{/if}
				<div class="acts"><button type="button" class="primary" data-refocus onclick={open} aria-disabled={opening ? 'true' : undefined}>{opening ? 'Opening…' : 'Open terminal'}</button></div>
			{/snippet}
		</TerminalView>
	{/if}
</Card>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
</style>
