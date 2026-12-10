<script lang="ts">
	import Logo from '../../lib/Logo.svelte';
	let { children } = $props();
</script>

<main class="card">
	<p class="brand-line"><Logo />ServerDock</p>
	{@render children()}
</main>
