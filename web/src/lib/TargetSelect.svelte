<script lang="ts">
	// Where the new backups of one thing go (plan 0042, A): the default, or one target. Used by a database, and later by a volume.
	import { kindWord, nameOf, type Target } from './targets';

	let { id, value = $bindable(), targets, keep }: { id: string; value: string; targets: Target[]; keep?: number } = $props();
	const byDefault = $derived(targets.find((t) => t.default));
</script>

<div class="field">
	<label for={id}>Target for new backups</label>
	<select {id} bind:value aria-describedby="{id}-hint">
		<option value="0">The default{byDefault ? ` (${nameOf(byDefault)})` : ''}</option>
		{#each targets as t (t.id)}<option value={String(t.id)}>{nameOf(t)} ({kindWord(t.kind)})</option>{/each}
	</select>
	<p id="{id}-hint" class="hint">
		Copies already made stay where they are. After a move, up to {keep ?? 'the number you keep of'} copies stay at the old place and are not cleaned up by themselves.
	</p>
</div>

<style>
	select {
		max-width: 100%;
	}
</style>
