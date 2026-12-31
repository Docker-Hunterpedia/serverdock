// The one menu of a page that opens at a point (right click) or under a button (plan 0051 D2). PopMenu draws it.
import type { MenuEntry } from './MenuButton.svelte';

type Point = { x: number; y: number };
export const popmenu = $state<{ open: boolean; label: string; items: MenuEntry[]; at: Point; anchor: DOMRect | null; from: HTMLElement | null }>({
	open: false,
	label: '',
	items: [],
	at: { x: 0, y: 0 },
	anchor: null,
	from: null
});

export function openMenu(label: string, items: MenuEntry[], at: Point | HTMLElement, from?: HTMLElement | null) {
	const anchor = at instanceof HTMLElement ? at.getBoundingClientRect() : null;
	Object.assign(popmenu, {
		open: true,
		label,
		items,
		anchor,
		at: anchor ? { x: anchor.right, y: anchor.bottom + 6 } : at,
		from: from ?? (at instanceof HTMLElement ? at : (document.activeElement as HTMLElement | null))
	});
}

export function closeMenu(refocus: boolean) {
	if (!popmenu.open) return;
	popmenu.open = false;
	if (refocus && popmenu.from?.isConnected) popmenu.from.focus({ preventScroll: true });
}

/** A right click, or the Menu key or Shift+F10 on `focus`, on something that has a menu. */
export function menuAsked(e: MouseEvent | KeyboardEvent): boolean {
	if (e instanceof KeyboardEvent && !(e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10'))) return false;
	e.preventDefault();
	return true;
}
