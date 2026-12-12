// The old Settings URLs (plan 0027 D4). SvelteKit's load cannot read the hash, so the redirect runs in the browser: once
// on mount (a full page load) and after every navigation (an in-app link to /settings/security#tokens-heading, or a hash
// change on the same page). The table is in settings.ts so a plain node test covers it.
import { goto, afterNavigate } from '$app/navigation';
import { onMount } from 'svelte';
import { redirectFor } from './settings';

function go(url: URL) {
	const to = redirectFor(url.pathname, url.hash);
	if (to) void goto(to, { replaceState: true });
}

/** Call once while a component is initialising. */
export default function redirectHash() {
	onMount(() => go(new URL(window.location.href)));
	afterNavigate((nav) => {
		if (nav.to) go(nav.to.url);
	});
}
