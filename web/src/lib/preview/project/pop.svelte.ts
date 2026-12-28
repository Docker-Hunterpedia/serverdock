// Preview only: the one menu of the project pages. It opens at a point (right click) or under a button, stays inside the
// window, and gives focus back to what opened it.
import type { PIconName } from './PIcon.svelte';

export type Entry = 'separator' | { label: string; icon?: PIconName; danger?: boolean; checked?: boolean; hint?: string; onpick: () => void };
type Menu = { open: boolean; label: string; items: Entry[]; x: number; y: number; anchor: DOMRect | null; from: HTMLElement | null };

export const menu = $state<Menu>({ open: false, label: '', items: [], x: 0, y: 0, anchor: null, from: null });

export function openMenu(label: string, items: Entry[], at: { x: number; y: number } | HTMLElement, from?: HTMLElement | null) {
	const anchor = at instanceof HTMLElement ? at.getBoundingClientRect() : null;
	Object.assign(menu, {
		open: true,
		label,
		items,
		anchor,
		x: anchor ? anchor.right : (at as { x: number }).x,
		y: anchor ? anchor.bottom + 6 : (at as { y: number }).y,
		from: from ?? (at instanceof HTMLElement ? at : (document.activeElement as HTMLElement | null))
	});
}
export function closeMenu(refocus: boolean) {
	if (!menu.open) return;
	menu.open = false;
	if (refocus && menu.from?.isConnected) menu.from.focus({ preventScroll: true });
}
