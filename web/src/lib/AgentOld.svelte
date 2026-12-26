<script lang="ts">
	// An enrolled server whose agent is older than what was asked (409 server_agent_old).
	let { server }: { server: string } = $props();
</script>

<p><a class="line" href="/servers/{encodeURIComponent(server)}">Upgrade the agent on {server}</a></p>

<style>
	.line {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
</style>
