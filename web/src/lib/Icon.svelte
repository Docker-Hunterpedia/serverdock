<script lang="ts">
	// A fixed set of icons for the navigation (plan 0016 D3). Decoration only: hidden from the accessibility
	// tree, and every item that uses one keeps its visible text. Drawn with currentColor so forced colours
	// and the dark variant change them too.
	type Name = 'overview' | 'services' | 'databases' | 'docker' | 'shield' | 'settings' | 'signout' | 'menu' | 'close' | 'sun' | 'moon' | 'monitor' | 'collapse' | 'expand' | 'servers';
	let { name }: { name: Name } = $props();
</script>

<svg class="icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
	{#if name === 'overview'}
		<rect x="3" y="3" width="7" height="7" rx="1.5" />
		<rect x="14" y="3" width="7" height="7" rx="1.5" />
		<rect x="3" y="14" width="7" height="7" rx="1.5" />
		<rect x="14" y="14" width="7" height="7" rx="1.5" />
	{:else if name === 'services'}
		<rect x="3" y="4" width="18" height="6" rx="1.5" />
		<rect x="3" y="14" width="18" height="6" rx="1.5" />
		<path d="M7 7h.01M7 17h.01" />
	{:else if name === 'databases'}
		<ellipse cx="12" cy="5.5" rx="7" ry="2.5" />
		<path d="M5 5.5v13c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5v-13M5 12c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5" />
	{:else if name === 'docker'}
		<rect x="3" y="11" width="4.5" height="4.5" />
		<rect x="9.75" y="11" width="4.5" height="4.5" />
		<rect x="16.5" y="11" width="4.5" height="4.5" />
		<rect x="9.75" y="5" width="4.5" height="4.5" />
		<path d="M2 19h20" />
	{:else if name === 'shield'}
		<path d="M12 3l7 3v5c0 4.5-3 8.5-7 10-4-1.5-7-5.5-7-10V6z" />
		<path d="M9 12l2 2 4-4" />
	{:else if name === 'settings'}
		<circle cx="12" cy="12" r="3" />
		<path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1L7 17M17 7l2.1-2.1" />
	{:else if name === 'signout'}
		<path d="M14 4h5v16h-5M10 8l-4 4 4 4M6 12h10" />
	{:else if name === 'menu'}
		<path d="M4 7h16M4 12h16M4 17h16" />
	{:else if name === 'sun'}
		<circle cx="12" cy="12" r="4" />
		<path d="M12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" />
	{:else if name === 'moon'}
		<path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5z" />
	{:else if name === 'monitor'}
		<rect x="3" y="4" width="18" height="12" rx="2" />
		<path d="M8 20h8M12 16v4" />
	{:else if name === 'servers'}
		<rect x="3" y="3" width="18" height="7" rx="1.5" />
		<rect x="3" y="14" width="18" height="7" rx="1.5" />
		<path d="M7 6.5h.01M7 17.5h.01M12 10v4" />
	{:else if name === 'collapse'}
		<rect x="3" y="4" width="18" height="16" rx="2" />
		<path d="M9 4v16M16 9l-3 3 3 3" />
	{:else if name === 'expand'}
		<rect x="3" y="4" width="18" height="16" rx="2" />
		<path d="M9 4v16M13 9l3 3-3 3" />
	{:else}
		<path d="M6 6l12 12M18 6L6 18" />
	{/if}
</svg>

<style>
	.icon {
		width: 1.125rem;
		height: 1.125rem;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
</style>
