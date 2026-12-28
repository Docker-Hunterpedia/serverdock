<script lang="ts" module>
	const PATHS = {
		git: 'M6 4v10M18 8.5a2.2 2.2 0 1 0 0-4.4 2.2 2.2 0 0 0 0 4.4ZM6 19.5a2.2 2.2 0 1 0 0-4.4 2.2 2.2 0 0 0 0 4.4ZM18 8.5c0 5-6 4.5-12 6.5',
		image: 'M12 3 4 7v10l8 4 8-4V7l-8-4ZM4 7l8 4 8-4M12 11v10',
		worker: 'M12 15.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7ZM12 3v3M12 18v3M3 12h3M18 12h3M5.6 5.6l2.2 2.2M16.2 16.2l2.2 2.2M5.6 18.4l2.2-2.2M16.2 7.8l2.2-2.2',
		database: 'M12 8c4 0 7-1.1 7-2.5S16 3 12 3 5 4.1 5 5.5 8 8 12 8ZM5 5.5v13C5 19.9 8 21 12 21s7-1.1 7-2.5v-13M5 12c0 1.4 3 2.5 7 2.5s7-1.1 7-2.5',
		cache: 'M13 3 5 13h6l-1 8 8-10h-6l1-8Z',
		plus: 'M12 5v14M5 12h14',
		minus: 'M5 12h14',
		fit: 'M4 9V5a1 1 0 0 1 1-1h4M15 4h4a1 1 0 0 1 1 1v4M20 15v4a1 1 0 0 1-1 1h-4M9 20H5a1 1 0 0 1-1-1v-4',
		arrange: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
		more: 'M5 11v2M12 11v2M19 11v2',
		deploy: 'M12 16V5M7 10l5-5 5 5M5 20h14',
		restart: 'M20 12a8 8 0 1 1-2.4-5.7M20 4v5h-5',
		logs: 'M5 6h14M5 10h14M5 14h9M5 18h11',
		key: 'M8 19a4 4 0 1 0 0-8 4 4 0 0 0 0 8ZM11 12l8-8M16 7l3 3',
		terminal: 'M4 5h16v14H4zM7 9l3 3-3 3M13 15h4',
		network: 'M12 8a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5ZM5 21a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5ZM19 21a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5ZM12 8v4M5 16v-4h14v4',
		globe: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18',
		external: 'M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5',
		open: 'M5 12h14M13 6l6 6-6 6',
		stop: 'M7 7h10v10H7z',
		play: 'M8 5v14l11-7-11-7Z',
		trash: 'M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5',
		chevron: 'm7 10 5 5 5-5',
		check: 'm5 12.5 4.5 4.5L19 7.5',
		edit: 'M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16v4ZM13.5 6.500l4 4',
		copy: 'M9 9h11v11H9zM5 15H4V4h11v1',
		lock: 'M6 11h12v9H6zM8.5 11V8a3.5 3.5 0 0 1 7 0v3',
		search: 'M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14ZM20 20l-4-4',
		template: 'M4 4h16v5H4zM4 13h7v7H4zM15 13h5v7h-5z',
		compose: 'M7 3h8l4 4v14H7zM15 3v4h4M10 12h6M10 16h6',
		import: 'M12 4v11M7 10l5 5 5-5M5 20h14',
		dot: 'M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10Z'
	} as const;
	export type PIconName = keyof typeof PATHS;
</script>

<script lang="ts">
	let { name }: { name: PIconName } = $props();
</script>

<svg class="picon" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d={PATHS[name]} /></svg>

<style>
	.picon {
		width: 1rem;
		height: 1rem;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.6;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
</style>
