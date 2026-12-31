// Which control opened a dialog, so focus can go back to it. Safari does not focus
// a button when it is clicked, so document.activeElement is not enough: the last
// clicked button, link or role=button is tracked as well.
let last: HTMLElement | null = null;

export function trackOpener(): () => void {
	const onClick = (e: Event) => {
		const el = (e.target as HTMLElement | null)?.closest?.('button, a, [role="button"]') as HTMLElement | null;
		if (el && !el.closest('dialog')) last = el;
	};
	document.addEventListener('click', onClick, true);
	return () => document.removeEventListener('click', onClick, true);
}

export function currentOpener(): HTMLElement | null {
	// A control that has focus is the opener. Otherwise (Safari does not focus a clicked
	// button, and a click may focus an ancestor with tabindex="-1" instead) it is the
	// last control that was clicked.
	const a = document.activeElement as HTMLElement | null;
	return a && a.matches('button, a[href], input, select, textarea, [role="button"], [tabindex="0"]') && !a.closest('dialog') ? a : last;
}

/**
 * Gives focus back to the control that opened a dialog. An action may remove or disable that control, at once or when its
 * result is read a moment later: focus then goes to the heading of its card, or of the page, never to nowhere. The watch
 * ends as soon as the person moves on.
 */
export function giveFocus(opener: HTMLElement, home: HTMLElement | null) {
	const usable = () => opener.isConnected && !opener.matches(':disabled') && opener.getClientRects().length > 0;
	const lost = () => !document.activeElement || document.activeElement === document.body || document.activeElement === opener || !!document.activeElement.closest('dialog:not([open])');
	const fall = () => {
		const h = home?.isConnected ? home : document.querySelector<HTMLElement>('main h1');
		h?.setAttribute('tabindex', '-1');
		h?.focus();
	};
	// Somebody who put the focus somewhere meanwhile keeps it there.
	if (!usable()) return void (lost() && fall());
	opener.focus();
	const stop = () => {
		watch.disconnect();
		removeEventListener('focusin', stop, true);
		removeEventListener('pointerdown', stop, true);
	};
	const watch = new MutationObserver(() => {
		if (usable()) return;
		stop();
		// After whoever changed the page has moved focus itself, if it does.
		setTimeout(() => lost() && fall());
	});
	watch.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['disabled'] });
	addEventListener('focusin', stop, true);
	addEventListener('pointerdown', stop, true);
}
