<script lang="ts">
	// Commands to run on the server, one on each line.
	let { lines }: { lines: string[] } = $props();
</script>

<pre><code>{lines.join('\n')}</code></pre>

<style>
	pre {
		margin: 0 0 0.75rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
