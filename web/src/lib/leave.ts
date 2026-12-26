// What happens when the person leaves a page while something of it is open or under way.
import { afterNavigate, beforeNavigate } from '$app/navigation';

/** What makes a page another page: its path and the project asked for. A hash or a filter does not. */
export const pageKey = (u: URL) => `${u.pathname}?${u.searchParams.get('project')}`;

/** For a dialog: a question asked on one page is not answered on another, also when a layout holds the dialog. */
export const closeOnLeave = (close: () => void) =>
	afterNavigate(({ from, to }) => {
		if (from && to && pageKey(from.url) !== pageKey(to.url)) close();
	});

/** Keeps the page while a secret that is shown once is on its way: left now, it would be made and never shown. */
export const holdWhile = (busy: () => boolean, say: () => void) =>
	beforeNavigate((nav) => {
		// Signing out and a lost session still leave.
		if (!busy() || nav.to?.url.pathname === '/signed-out' || nav.to?.url.pathname === '/login') return;
		nav.cancel();
		say();
	});
