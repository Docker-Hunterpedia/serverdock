import { tick } from 'svelte';

/** The result of a change is at the top of the page and its button may be far down: focus goes to it. */
export const focusStatus = () =>
	tick().then(() => {
		const el = document.querySelector<HTMLElement>('main .alerts [role="status"]');
		el?.focus();
		// what arrives with the message can push it off the screen again, and focus() does not scroll twice
		requestAnimationFrame(() => el?.scrollIntoView({ block: 'nearest' }));
	});
