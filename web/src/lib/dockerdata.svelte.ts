// The Docker page's shared state (plan 0022): one inventory read for the four tabs, kept while the tabs change.
import { getContext, setContext } from 'svelte';
import { loadErrorMessage } from './services';
import { readInventory, type Inventory, type Kind } from './docker';

export class DockerData {
	inv: Inventory | undefined = $state();
	loadError: string | null = $state(null);
	loading = $state(false);
	/** Said in the page's status region. */
	status = $state('');
	/** The enrolled server shown; empty for this one. */
	server = $state('');
	/** Set by the layout: opens the prune dialog for a kind; `opener` gets focus back when it closes. */
	openPrune: (kind: Kind, opener: HTMLElement | null) => void = () => {};
	private ctrl: AbortController | undefined;

	/** False: a newer read replaced this one, and its answer was not used. */
	async load(fresh = false): Promise<boolean> {
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		this.loading = true;
		try {
			const out = await readInventory(fresh, this.server, c.signal);
			if (c !== this.ctrl) return false;
			this.inv = out;
			this.loadError = null;
		} catch (e) {
			if (c !== this.ctrl) return false;
			const msg = await loadErrorMessage(e);
			// A failed read never keeps the old lists on screen as if they were current.
			if (msg !== undefined) {
				this.loadError = msg;
				this.inv = undefined;
			}
		} finally {
			if (c === this.ctrl) this.loading = false;
		}
		return c === this.ctrl;
	}
	/** Another server: the lists of the last one go at once, and its own are read. */
	show(server: string) {
		if (server === this.server && this.inv) return;
		this.server = server;
		this.inv = undefined;
		this.loadError = null;
		this.status = '';
		void this.load();
	}
	stop() {
		this.ctrl?.abort();
	}
}

const KEY = Symbol('docker');
export const provideDocker = (d: DockerData) => setContext(KEY, d);
export const useDocker = () => getContext<DockerData>(KEY);
