// The Docker page's shared state (plan 0022): one inventory read for the four tabs, kept while the tabs change.
import { getContext, setContext, type Snippet } from 'svelte';
import { ApiError } from './api';
import { getUsage, type Top } from './overview';
import { loadErrorMessage } from './services';
import { readInventory, type Inventory, type Kind } from './docker';

export class DockerData {
	inv: Inventory | undefined = $state();
	/** What ServerDock's own containers use; this server only, and undefined when it could not be read. */
	usage: Top | undefined = $state();
	loadError: string | null = $state(null);
	loading = $state(false);
	/** The enrolled server's agent is too old to be asked. */
	agentOld = $state(false);
	/** Said in the page's status region. */
	status = $state('');
	/** The enrolled server shown; empty for this one. */
	server = $state('');
	/** Set by the layout: opens the prune dialog for a kind; `opener` gets focus back when it closes. */
	openPrune: (kind: Kind, opener: HTMLElement | null) => void = () => {};
	/** The tabs of the four lists, drawn by the list on the row of its filters. */
	tabs: Snippet | undefined;
	private ctrl: AbortController | undefined;

	/** False: a newer read replaced this one, and its answer was not used. */
	async load(fresh = false): Promise<boolean> {
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		this.loading = true;
		try {
			const [out, usage] = await Promise.all([readInventory(fresh, this.server, c.signal), this.server ? undefined : getUsage(c.signal).catch(() => undefined)]);
			if (c !== this.ctrl) return false;
			this.usage = usage;
			this.inv = out;
			this.loadError = null;
			this.agentOld = false;
		} catch (e) {
			if (c !== this.ctrl) return false;
			const msg = await loadErrorMessage(e);
			// A failed read never keeps the old lists on screen as if they were current.
			if (msg !== undefined) {
				this.loadError = msg;
				this.agentOld = e instanceof ApiError && e.code === 'server_agent_old';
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
		const other = server !== this.server;
		this.server = server;
		this.inv = undefined;
		this.loadError = null;
		this.agentOld = false;
		this.status = '';
		void this.load().then((used) => {
			// Said once the other server's lists are there.
			if (used && other && !this.loadError) this.status = `Showing Docker on ${server || 'this server'}.`;
		});
	}
	stop() {
		this.ctrl?.abort();
	}
}

const KEY = Symbol('docker');
export const provideDocker = (d: DockerData) => setContext(KEY, d);
export const useDocker = () => getContext<DockerData>(KEY);
