// The one breakpoint of the panel (56.25rem) as a value, for what is another element on a phone and not only another look.
const mq = matchMedia('(min-width: 56.25rem)');
export const screen = $state({ wide: mq.matches });
const read = () => (screen.wide = mq.matches);
mq.addEventListener('change', read);
addEventListener('resize', read); // some mobile browsers do not fire the media query's change event

// The sidebar of a wide screen: open until it is closed, and this browser remembers which (as it does the theme).
const KEY = 'sd-sidebar';
const kept = () => {
	try {
		return localStorage.getItem(KEY) !== 'closed';
	} catch {
		return true;
	}
};
export const sidebar = $state({ open: kept() });
export function setSidebar(open: boolean) {
	sidebar.open = open;
	try {
		if (open) localStorage.removeItem(KEY);
		else localStorage.setItem(KEY, 'closed');
	} catch {
		/* blocked storage: applied now, not remembered */
	}
}
