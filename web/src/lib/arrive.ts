/**
 * For a card a link points at (/page#id) that is drawn after the page's data: once drawn it is scrolled to and its
 * heading takes the focus. The frame's wait lets the route change's own focus on the <h1> happen first.
 */
export function arriveAt(id: string) {
	if (location.hash !== `#${id}`) return;
	requestAnimationFrame(() => {
		const h = document.getElementById(`${id}-title`);
		if (!h) return;
		h.tabIndex = -1;
		h.focus({ preventScroll: true });
		h.closest('section')?.scrollIntoView({ block: 'start' });
	});
}
