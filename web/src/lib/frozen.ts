/**
 * A form marked `data-hold="true"` keeps what was sent while its request runs. It is not `inert`, which takes the fields
 * from a screen reader and drops the focus: they stay focusable and readable, and take no typing, choice or button.
 */
export function holdBusyForms() {
	// The value before a change: a phone keyboard's composing cannot be refused, only put back.
	const was = new WeakMap<EventTarget, string>();
	const stop = (e: Event) => {
		const t = e.target as HTMLSelectElement;
		if (e.type === 'focusin') return void was.set(t, t.value);
		if (e.type === 'beforeinput') was.set(t, t.value);
		if (!t.closest?.('[data-hold="true"]')) return void (e.type === 'change' && was.set(t, t.value));
		// Keys that only move or leave are let through; on a select or a radio button the arrows choose.
		const key = (e as KeyboardEvent).key;
		if (e.type === 'keydown' && (key === 'Tab' || key === 'Escape' || !t.matches('select, [type=radio]'))) return;
		if (e.type === 'mousedown' && !t.matches('select')) return;
		e.preventDefault();
		e.stopPropagation();
		// What cannot be refused beforehand is put back.
		if (e.type !== 'keydown' && was.has(t) && !t.matches('[type=checkbox], [type=radio], [type=file]')) t.value = was.get(t)!;
	};
	for (const type of ['focusin', 'beforeinput', 'click', 'keydown', 'mousedown', 'input', 'change']) document.addEventListener(type, stop, true);
}
