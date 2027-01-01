// The demo's stand-ins for the ways out of a page that stay open: the live log's WebSocket and EventSource. Nothing is
// opened; the live log gets a made-up line about every second until the page closes it.
const LINES = ['GET /healthz 200 1ms', 'GET / 200 14ms', 'GET /products 200 22ms', 'POST /cart 201 31ms', 'cache hit products:list', 'GET /products/42 200 18ms'];
export const SAMPLE_OUTPUT = 'Sample output of the demo';

export function fakeWebSocket({ visible = () => Boolean(1), every = 1000, setInterval = globalThis.setInterval, clearInterval = globalThis.clearInterval, setTimeout = globalThis.setTimeout } = {}) {
	return class DemoSocket {
		static CONNECTING = 0;
		static OPEN = 1;
		static CLOSING = 2;
		static CLOSED = 3;
		readyState = 0;
		onopen = null;
		onmessage = null;
		onclose = null;
		onerror = null;
		#timer;
		constructor(url) {
			this.url = String(url);
			const logs = /\/api\/v1\/services\/[^/]+\/[^/]+\/logs\/live(\?|$)/.test(this.url);
			setTimeout(() => {
				if (this.readyState !== 0) return;
				if (!logs || !visible()) return this.close(1000, 'The terminal is not in the demo');
				this.readyState = 1;
				this.onopen?.({ type: 'open' });
				this.#send(SAMPLE_OUTPUT);
				let n = 0;
				this.#timer = setInterval(() => this.#send(`${new Date().toISOString()} ${LINES[n++ % LINES.length]}`), every);
			}, 0);
		}
		#send(line) {
			if (this.readyState === 1) this.onmessage?.({ type: 'message', data: `${line}\n` });
		}
		send() {}
		close(code = 1000, reason = '') {
			if (this.readyState === 3) return;
			this.readyState = 3;
			clearInterval(this.#timer);
			this.onclose?.({ type: 'close', code, reason });
		}
	};
}
