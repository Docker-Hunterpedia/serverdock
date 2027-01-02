<script lang="ts" module>
	export type NavIcon = 'unlock' | 'eye' | 'eyeoff' | 'overview' | 'services' | 'databases' | 'docker' | 'shield' | 'settings' | 'signout' | 'menu' | 'close' | 'sun' | 'moon' | 'monitor' | 'collapse' | 'expand' | 'servers' | 'lockshield' | 'key' | 'globe' | 'lock' | 'cert' | 'bell' | 'pkg' | 'wrench' | 'archive' | 'refresh' | 'disk' | 'people' | 'phone' | 'chevron' | 'plus' | 'search' | 'list' | 'more' | 'book' | 'download' | 'arrange' | 'fit' | 'play' | 'stop' | 'external' | 'copy' | 'info' | 'up' | 'restart' | 'terminal' | 'import' | 'broom' | 'link' | 'chart' | 'code' | 'clock' | 'palette' | 'home' | 'question' | 'filter';
</script>

<script lang="ts">
	// A fixed set of icons for the navigation and the Settings cards (plan 0016 D3). Decoration only: hidden from the accessibility
	// tree, and every item that uses one keeps its visible text. Drawn with currentColor so forced colours
	// and the dark variant change them too.
	let { name }: { name: NavIcon } = $props();
</script>

<svg class="icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
	{#if name === 'palette'}
		<path d="M12 3a9 9 0 1 0 0 18c1.2 0 1.9-.8 1.9-1.8 0-1.2-1-1.5-1-2.6 0-.9.7-1.6 1.7-1.6H17a4 4 0 0 0 4-4c0-4.4-4-8-9-8Z" />
		<path d="M7.5 12h.01M9.5 8h.01M14 7.5h.01" />
	{:else if name === 'question'}
		<circle cx="12" cy="12" r="9" />
		<path d="M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.3-1 .8-1 1.5v.4M12 17h.01" />
	{:else if name === 'home'}
		<path d="M3 11 12 4l9 7" />
		<path d="M5 10v10h14V10M10 20v-5h4v5" />
	{:else if name === 'overview'}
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
		<path d="M10 4H5v16h5M15 8l4 4-4 4M19 12H9" />
	{:else if name === 'chart'}
		<path d="M4 20V10M10 20V4M16 20v-7M21 20H3" />
	{:else if name === 'code'}
		<path d="m8 7-5 5 5 5M16 7l5 5-5 5" />
	{:else if name === 'clock'}
		<circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" />
	{:else if name === 'info'}
		<circle cx="12" cy="12" r="9" /><path d="M12 11v5M12 8h.01" />
	{:else if name === 'up'}
		<path d="M12 20V5M6 11l6-6 6 6" />
	{:else if name === 'restart'}
		<path d="M4 12a8 8 0 1 0 2.4-5.7M4 4v5h5" />
	{:else if name === 'terminal'}
		<rect x="3" y="4" width="18" height="16" rx="2" /><path d="m7 9 3 3-3 3M13 15h4" />
	{:else if name === 'import'}
		<path d="M14 3H6v18h12V7zM14 3v4h4M12 11v6M9 14l3 3 3-3" />
	{:else if name === 'broom'}
		<path d="M19 4l-6 7M9 10c3-2 7 1 6 5l-3 5H5c2-2 2-7 4-10z" />
	{:else if name === 'link'}
		<path d="M10 14a4 4 0 0 0 6 0l3-3a4 4 0 0 0-6-6l-1 1M14 10a4 4 0 0 0-6 0l-3 3a4 4 0 0 0 6 6l1-1" />
	{:else if name === 'arrange'}
		<rect x="3" y="3" width="7" height="7" rx="1" /><rect x="14" y="3" width="7" height="7" rx="1" /><rect x="14" y="14" width="7" height="7" rx="1" /><rect x="3" y="14" width="7" height="7" rx="1" />
	{:else if name === 'fit'}
		<path d="M4 9V4h5M15 4h5v5M20 15v5h-5M9 20H4v-5" />
	{:else if name === 'external'}
		<path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />
	{:else if name === 'copy'}
		<rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h9a1 1 0 0 1 1 1" />
	{:else if name === 'play'}
		<path d="M7 5l12 7-12 7z" />
	{:else if name === 'stop'}
		<rect x="6" y="6" width="12" height="12" rx="1.5" />
	{:else if name === 'book'}
		<path d="M12 6.5C10.5 5 8 4.5 4 4.5v14c4 0 6.5.5 8 2 1.5-1.5 4-2 8-2v-14c-4 0-6.5.5-8 2zM12 6.5v14" />
	{:else if name === 'download'}
		<path d="M12 4v11M7.5 10.5 12 15l4.5-4.5M5 20h14" />
	{:else if name === 'more'}
		<path d="M5 12h.01M12 12h.01M19 12h.01" stroke-width="3" />
	{:else if name === 'menu'}
		<path d="M4 7h16M4 12h16M4 17h16" />
	{:else if name === 'sun'}
		<circle cx="12" cy="12" r="4" />
		<path d="M12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" />
	{:else if name === 'unlock'}
		<rect x="5" y="11" width="14" height="9" rx="2" /><path d="M8 11V8a4 4 0 0 1 7.7-1.5" />
	{:else if name === 'eye'}
		<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z" /><circle cx="12" cy="12" r="2.75" />
	{:else if name === 'eyeoff'}
		<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12zM4 20L20 4" />
	{:else if name === 'moon'}
		<path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5z" />
	{:else if name === 'monitor'}
		<rect x="3" y="4" width="18" height="12" rx="2" />
		<path d="M8 20h8M12 16v4" />
	{:else if name === 'phone'}
		<rect x="7" y="3" width="10" height="18" rx="2" />
		<path d="M11 18h2" />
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
	{:else if name === 'lockshield'}
		<path d="M12 3 4.5 6v5.5c0 4.6 3.2 8.2 7.5 9.5 4.3-1.3 7.5-4.9 7.5-9.5V6z" /><rect x="9" y="11" width="6" height="5" rx="1" /><path d="M10 11V9.5a2 2 0 0 1 4 0V11" />
	{:else if name === 'key'}
		<circle cx="8" cy="15" r="4" /><path d="m11 12 9-9M16 7l3 3M13.5 9.5l2 2" />
	{:else if name === 'globe'}
		<circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3z" />
	{:else if name === 'lock'}
		<rect x="5" y="10.5" width="14" height="10" rx="2" /><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3" />
	{:else if name === 'cert'}
		<path d="M14 3H6v17h7" /><path d="M14 3l5 5v4M14 3v5h5" /><circle cx="17.5" cy="16" r="3" /><path d="m16 18.6-.6 2.9 2.1-1.1 2.1 1.1-.6-2.9" />
	{:else if name === 'bell'}
		<path d="M6 16v-5a6 6 0 0 1 12 0v5l1.5 2h-15z" /><path d="M10 20.5a2 2 0 0 0 4 0" />
	{:else if name === 'pkg'}
		<path d="M4 7h16v13H4zM4 7l2-3h12l2 3M9.5 11h5" />
	{:else if name === 'wrench'}
		<path d="M14.5 5.5a4 4 0 0 0-5.3 5.3L4 16v4h4l5.2-5.2a4 4 0 0 0 5.3-5.3l-2.6 2.6-2.4-.4-.4-2.4z" />
	{:else if name === 'archive'}
		<rect x="3" y="4" width="18" height="5" rx="1" /><path d="M5 9v10a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V9M10 13h4" />
	{:else if name === 'refresh'}
		<path d="M20 11a8 8 0 0 0-14.3-4.3L4 8.5M4 4v4.5h4.5M4 13a8 8 0 0 0 14.3 4.3l1.7-1.8M20 20v-4.5h-4.5" />
	{:else if name === 'people'}
		<circle cx="9" cy="8" r="3.5" /><path d="M3 20v-1a6 6 0 0 1 12 0v1M16 5a3.5 3.5 0 0 1 0 6.5M18 14.5a5 5 0 0 1 3 4.5v1" />
	{:else if name === 'filter'}
		<path d="M4 6h16M7 12h10M10 18h4" />
	{:else if name === 'chevron'}
		<path d="m6 9 6 6 6-6" />
	{:else if name === 'plus'}
		<path d="M12 5v14M5 12h14" />
	{:else if name === 'search'}
		<circle cx="11" cy="11" r="6.5" /><path d="m20 20-4.3-4.3" />
	{:else if name === 'list'}
		<path d="M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01" />
	{:else if name === 'disk'}
		<rect x="3" y="13" width="18" height="7" rx="2" /><path d="M5 13 7.5 5h9L19 13M16.5 16.5h.01" />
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
