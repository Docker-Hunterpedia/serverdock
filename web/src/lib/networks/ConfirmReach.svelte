<script lang="ts">
	// What a change of networks does, asked before it is made: one plain sentence, then who stops and who starts reaching.
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import { grouped } from './networks';

	let confirm: ConfirmDialog | undefined = $state();
	let lead = $state('');
	let groups = $state(grouped([]));
	export function ask(q: { title: string; button: string; lead: string; lines: string[]; danger?: boolean }) {
		lead = q.lead;
		groups = grouped(q.lines);
		return confirm!.ask({ title: q.title, lines: [], confirm: q.button, danger: q.danger });
	}
</script>

<ConfirmDialog bind:this={confirm}>
	{#if lead}<p>{lead}</p>{/if}
	{#each [['Networks', groups.other], ['Stop reaching', groups.stop], ['Start reaching', groups.start]] as const as [name, lines] (name)}
		{#if lines.length}
			<p><strong>{name}</strong></p>
			<ul>{#each lines as l (l)}<li>{l}</li>{/each}</ul>
		{/if}
	{/each}
	<p>It applies now, without a restart.{#if groups.stop.length}{' '}Open connections between services that part are closed.{/if}</p>
</ConfirmDialog>
