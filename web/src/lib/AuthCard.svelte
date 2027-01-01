<script lang="ts">
	// The one card of the sign-in, two-factor, setup and signed-out screens (plan 0025 D6): centred in the window, the mark and
	// the name above a centred heading. `wide` is the setup wizard's 560 px card.
	import type { Snippet } from 'svelte';
	import Logo from './Logo.svelte';
	let { wide = false, children }: { wide?: boolean; children: Snippet } = $props();
</script>

<div class="auth-page">
	<main class={['card auth', { wide }]}>
		<p class="brand"><Logo big />ServerDock</p>
		{@render children()}
	</main>
</div>
