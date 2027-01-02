// A row of tabs or choices that scrolls sideways keeps the current one in sight: when the page opens, when the current
// one changes and when the row gets another width. Only the row scrolls, never the page.
export function reveal(strip: HTMLElement) {
	let at: Element | null = null;
	let width = '';
	const show = () => {
		const a = strip.querySelector<HTMLElement>('[aria-current], [aria-pressed="true"]');
		const now = `${strip.clientWidth} ${strip.scrollWidth}`;
		if (!a || (a === at && now === width)) return;
		const box = a.closest<HTMLElement>('.chips') ?? strip;
		if (!box.clientWidth) return;
		[at, width] = [a, now];
		const b = box.getBoundingClientRect();
		const r = a.getBoundingClientRect();
		if (r.left < b.left + 24 || r.right > b.right - 24) box.scrollLeft += r.left - b.left - (b.width - r.width) / 2;
	};
	const mo = new MutationObserver(show);
	mo.observe(strip, { subtree: true, childList: true, attributes: true, attributeFilter: ['aria-current', 'aria-pressed'] });
	const ro = new ResizeObserver(() => requestAnimationFrame(show));
	ro.observe(strip);
	void document.fonts?.ready.then(() => ((at = null), show()));
	return () => {
		mo.disconnect();
		ro.disconnect();
	};
}
