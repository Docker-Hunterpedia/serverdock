// The filter of a service's settings: a section, or a field in it, that does not have the words is hidden, not removed, so
// nothing typed is lost. A section whose name matches is shown whole. Only what the filter hid is shown again by it.
const has = (el: Element | null | undefined, q: string) => !!el?.textContent?.toLowerCase().includes(q);

function hide(el: HTMLElement, on: boolean) {
	if (on === el.hasAttribute('data-filtered')) return;
	el.toggleAttribute('data-filtered', on);
	el.hidden = on;
}

/** Hides what does not match and says how many sections are left. */
export function filterSettings(root: HTMLElement, query: string): number {
	const q = query.trim().toLowerCase();
	let shown = 0;
	for (const part of root.querySelectorAll<HTMLElement>('[data-part]')) {
		const named = !q || part.dataset.title!.toLowerCase().includes(q);
		// A part whose form is not made of sections is matched as a whole.
		const sections = [...part.querySelectorAll<HTMLElement>('section')];
		let any = named || (!sections.length && has(part, q));
		for (const section of sections) {
			const whole = named || has(section.querySelector('h2'), q);
			const fields = [...section.querySelectorAll<HTMLElement>('.field, fieldset')];
			const hit = whole ? [] : fields.filter((f) => has(f, q));
			const match = whole || has(section, q);
			for (const f of fields) hide(f, hit.length > 0 && !hit.some((h) => h.contains(f) || f.contains(h)));
			hide(section, !match);
			any ||= match;
		}
		hide(part, !any);
		if (any) shown++;
	}
	return shown;
}
