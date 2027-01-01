// sd-demo-layer: the public demo of the dashboard. The build of demo/ puts this import first in src/hooks.client.ts, before
// the router starts. It replaces every way a script can send something with answers from sample data, and never keeps or
// calls the browser's own. The page's policy (connect-src 'none') blocks whatever would still try.
import { createDemo, NO_SAMPLE, NOTHING_CHANGED } from './answer.mjs';
import { fakeWebSocket } from './sockets.mjs';

declare const __SD_DEMO_VERSION__: string;
type Out = { status: number; body: unknown; delay?: number };

const BAR = 'sd-demo-bar';
const OFF = 'Not in the demo';
// A name in an address is shown on the page. None has a space, so a sentence in a link is somebody's message: not shown.
try {
	if (/\s/.test(decodeURIComponent(location.pathname + location.search).replace(/\+/g, ' '))) history.replaceState(null, '', '/');
} catch {
	history.replaceState(null, '', '/');
}

const demo = createDemo({ version: __SD_DEMO_VERSION__ });
/** For the browser test: the reads that had no sample. */
const seen: { layer: string; missing: string[] } = { layer: 'sd-demo-layer', missing: [] };
Object.assign(globalThis, { __sdDemo: seen });

// No bar, no success: the bar that says this is a demo must be in the page and visible.
function barVisible(): boolean {
	const el = document.getElementById(BAR);
	if (!el || el.getBoundingClientRect().height <= 0) return false;
	const style = getComputedStyle(el);
	if (style.display === 'none' || style.visibility !== 'visible' || Number(style.opacity) < 1) return false;
	return el.checkVisibility?.({ opacityProperty: true, visibilityProperty: true } as CheckVisibilityOptions) ?? true;
}

function answer(method: string, path: string, headers: Record<string, string>, body: unknown): Out {
	if (!barVisible()) return { status: 503, body: { error: { code: 'demo', message: NOTHING_CHANGED } } };
	const out: Out = demo.answer(method, path, headers, body as object);
	if ((out.body as { error?: { message?: string } }).error?.message === NO_SAMPLE) seen.missing.push(path);
	return out;
}

const parsed = (body: unknown): unknown => {
	try {
		return typeof body === 'string' ? JSON.parse(body) : {};
	} catch {
		return {};
	}
};

const aborted = () => new DOMException('The request was cancelled.', 'AbortError');

async function fetchDemo(input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> {
	const request = input instanceof Request ? input : undefined;
	const url = new URL(request ? request.url : String(input), location.href);
	if (url.origin !== location.origin) throw new TypeError('The demo sends nothing.');
	const signal = init.signal ?? request?.signal;
	if (signal?.aborted) throw aborted();
	const headers = Object.fromEntries(new Headers(init.headers ?? request?.headers).entries());
	const out = answer((init.method ?? request?.method ?? 'GET').toUpperCase(), url.pathname, headers, parsed(init.body));
	await new Promise<void>((resolve, reject) => {
		const timer = setTimeout(resolve, out.delay ?? 0);
		signal?.addEventListener('abort', () => (clearTimeout(timer), reject(aborted())), { once: true });
	});
	return new Response(JSON.stringify(out.body), { status: out.status, headers: { 'Content-Type': 'application/json' } });
}

/** Only an upload of a state backup uses it, and its file field is disabled. */
class DemoRequest {
	upload = {};
	status = 0;
	responseText = '';
	onload: (() => void) | null = null;
	onerror: (() => void) | null = null;
	onabort: (() => void) | null = null;
	open() {}
	setRequestHeader() {}
	send() {
		setTimeout(() => {
			this.status = 409;
			this.responseText = JSON.stringify({ error: { code: 'demo', message: NOTHING_CHANGED } });
			this.onload?.();
		}, 0);
	}
	abort() {
		this.onabort?.();
	}
}

class DemoEvents {
	static CLOSED = 2;
	readyState = 2;
	onerror: (() => void) | null = null;
	constructor() {
		setTimeout(() => this.onerror?.(), 0);
	}
	close() {}
}

Object.assign(globalThis, { fetch: fetchDemo, XMLHttpRequest: DemoRequest, EventSource: DemoEvents, WebSocket: fakeWebSocket({ visible: barVisible }) });
Object.defineProperty(navigator, 'sendBeacon', { value: () => false, configurable: true });
// The dashboard's own worker is never registered: the demo build has no such file.
if (navigator.serviceWorker) Object.defineProperty(navigator.serviceWorker, 'register', { value: () => Promise.reject(new DOMException('Not in the demo.', 'SecurityError')), configurable: true });

// Fields that would take a secret are disabled, also those that appear later. Nothing typed would leave the browser
// anyway; this is so that nobody types a real password, token or key into a demo. Every editable text area counts: the
// dashboard's are for keys, certificates, variables and files.
const SECRET_NAME = /password|passphrase|secret|token|recovery code|reset code|private key|api key|webhook url/i;
const TEXT = new Set(['text', 'search', 'email', 'url', 'tel', 'number', '']);
const notes = new Map<Element, HTMLElement>();

function secret(el: Element): boolean {
	if (el instanceof HTMLTextAreaElement) return !el.readOnly;
	if (el instanceof HTMLButtonElement) return el.classList.contains('filebtn') || (location.pathname === '/settings/devices' && el.textContent?.trim() === 'Switch on');
	if (!(el instanceof HTMLInputElement)) return false;
	if (el.type === 'password' || el.type === 'file' || el.autocomplete === 'one-time-code') return true;
	return TEXT.has(el.type) && SECRET_NAME.test(`${el.labels?.[0]?.textContent ?? ''} ${el.getAttribute('aria-label') ?? ''}`);
}

function disable(el: HTMLInputElement | HTMLTextAreaElement | HTMLButtonElement) {
	if (!el.disabled) el.disabled = true;
	if (!el.hasAttribute('data-sd-demo-off')) el.setAttribute('data-sd-demo-off', '');
	const described = el.getAttribute('aria-describedby') ?? '';
	if (!described.split(' ').includes('sd-demo-off')) el.setAttribute('aria-describedby', `${described} sd-demo-off`.trim());
	if (el instanceof HTMLButtonElement) return;
	const file = el instanceof HTMLInputElement && el.type === 'file';
	// The app's own text stays in a text area (the variables' editor draws over it); it was never typed here.
	if (!file && el instanceof HTMLInputElement && el.value) el.value = '';
	if (el.placeholder !== OFF) el.placeholder = OFF;
	// A file field and the boxes of a code show no placeholder: the words stand after them.
	if ((file && !(el as HTMLElement).hidden) || el.autocomplete === 'one-time-code') {
		if (notes.get(el)?.isConnected) return;
		const note = document.createElement('p');
		note.className = 'sd-demo-note';
		note.textContent = OFF;
		(el.closest('.otp') ?? el).after(note);
		notes.set(el, note);
	}
}

function sweep() {
	if (!document.getElementById('sd-demo-off')) {
		const words = document.createElement('span');
		words.id = 'sd-demo-off';
		words.hidden = true;
		words.textContent = OFF;
		document.body.append(words);
	}
	for (const [el, note] of notes) if (!el.isConnected) (note.remove(), notes.delete(el));
	for (const el of document.querySelectorAll<HTMLInputElement>('input, textarea, button')) if (secret(el)) disable(el);
}

new MutationObserver(sweep).observe(document.documentElement, { subtree: true, childList: true, attributes: true, attributeFilter: ['disabled', 'type', 'readonly', 'placeholder', 'aria-describedby'] });
sweep();

// The dashboard's own sticky parts and dialogs start below the bar, whatever its height is.
const bar = document.getElementById(BAR);
if (bar) {
	const height = () => document.documentElement.style.setProperty('--sd-demo-h', `${bar.offsetHeight}px`);
	new ResizeObserver(height).observe(bar);
	height();
}
