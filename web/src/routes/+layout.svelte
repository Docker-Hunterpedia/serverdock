<script lang="ts">
	import '../app.css';
	import { afterNavigate } from '$app/navigation';
	import { tick } from 'svelte';
	import { holdBusyForms } from '../lib/frozen';
	import { pageKey } from '../lib/leave';

	let { children } = $props();

	// On a route change focus moves to the new page's <h1> (never on the first load,
	// so the skip link stays the first tab stop).
	afterNavigate(async (nav) => {
		// The same page with another filter or server in its address is not a new page: focus
		// stays on what changed it.
		if (nav.type === 'enter' || (nav.from && nav.to && pageKey(nav.from.url) === pageKey(nav.to.url))) return;
		await tick();
		document.querySelector<HTMLElement>('h1[tabindex="-1"]')?.focus();
	});
	holdBusyForms(); // the app runs in the browser only
</script>

{@render children()}
