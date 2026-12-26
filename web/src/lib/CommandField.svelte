<script lang="ts">
	// One command (plan 0037): a line, and whether a shell runs it. The server stores a list of arguments either way.
	import Field from './Field.svelte';
	import type { CommandLine } from './tasks';
	let { id, label, hint, error, describedby, line = $bindable() }: { id: string; label: string; hint?: string; error?: string; describedby?: string; line: CommandLine } = $props();
</script>

<Field {id} {label} {hint} {error} {describedby} bind:value={line.text} />
<label class="chk sh"><input type="checkbox" bind:checked={line.shell} /><span>Run with a shell<span class="sr"> ({label})</span></span> <span class="small">/bin/sh: needed for &amp;&amp;, | and $NAME</span></label>

<style>
	.sh {
		flex-wrap: wrap;
		margin: -0.5rem 0 0.75rem;
	}
	.sh .small {
		display: inline;
	}
</style>
