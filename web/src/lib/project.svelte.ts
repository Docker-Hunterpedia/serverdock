// What the pages of one project share (plan 0051 D2): its services and the lines between them. The layout creates it.
// Nothing is read on a timer, except while a card says a deploy, a restart, a Stop or a Start is under way and the page is visible.
import { getContext, setContext } from 'svelte';
import { runAction } from './api';
import type { ProjectRef } from './environments';
import type { MenuEntry } from './MenuButton.svelte';
import type { Link } from './projectgraph';
import type { CardPosition } from './canvaslayout';
import { POLL_LIMIT_MS } from './domainwatch.svelte';
import { listProjectRefs, listServices, loadErrorMessage, stateInfo, type Service } from './services';

const KEY = Symbol('project');
const EVERY_MS = 4000;

/** A deploy, a restart, a Stop or a Start that has not ended. */
export const working = (s: Service) => s.state === 'restarting' || s.state === 'stopping' || s.state === 'starting' || !!s.restart || s.last_deploy?.status === 'queued' || s.last_deploy?.status === 'running';

export class ProjectCtx {
	services: Service[] | undefined = $state.raw();
	ref: ProjectRef | undefined = $state();
	refs: ProjectRef[] = $state.raw([]);
	known = $state(true);
	loadedAt = $state(Date.now());
	loading = $state(true);
	error: string | null = $state(null);
	status = $state('');
	links: Link[] = $state.raw([]);
	unread: string[] = $state.raw([]);
	linksFailed = $state(false);
	/** The labels of the production project; '' when it has none. */
	title = $state('');
	description = $state('');
	/** Saved places of the canvas; undefined until they were read. */
	positions: CardPosition[] | undefined = $state.raw();
	/** Set by the layout: moves focus to the alert or the status line. */
	focusAlert: (() => void) | undefined;
	/** Set by the layout: the menu of one service. */
	menu: ((s: Service) => MenuEntry[]) | undefined;
	/** Set by the layout: what can be created in this project; nothing for a member. */
	create: () => MenuEntry[] = () => [];
	private ctrl: AbortController | undefined;
	private timer: ReturnType<typeof setTimeout> | undefined;
	/** When the following began: a service that restarts for ever is not read for ever. */
	private since = 0;

	constructor(readonly project: string) {}

	list = $derived(this.services ?? []);

	async load(announce = false) {
		this.ctrl?.abort();
		clearTimeout(this.timer);
		const c = (this.ctrl = new AbortController());
		this.since = Date.now();
		this.loading = true;
		if (announce) [this.error, this.status] = [null, 'Refreshing…'];
		try {
			const [list, refs] = await Promise.all([listServices(c.signal), listProjectRefs(c.signal)]);
			if (c !== this.ctrl) return;
			const ended = this.ended(list.filter((s) => s.project === this.project));
			this.refs = refs;
			this.ref = refs.find((r) => r.name === this.project);
			this.known = !!this.ref || this.list.length > 0;
			this.loadedAt = Date.now();
			this.error = null;
			if (announce) this.status = `Updated. ${this.list.length} ${this.list.length === 1 ? 'service' : 'services'}.`;
			if (ended) this.status = ended;
			void this.loadLinks(c);
			this.follow();
		} catch (e) {
			if (c !== this.ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			this.services = undefined;
			await this.alert(msg);
		} finally {
			if (c === this.ctrl) this.loading = false;
		}
	}

	/** Takes the services just read, and says how each one that was at work has ended. */
	private ended(next: Service[]): string {
		const was = new Map(this.list.filter(working).map((s) => [s.service, s.last_deploy?.status === 'queued' || s.last_deploy?.status === 'running']));
		this.services = next;
		return next
			.filter((s) => was.has(s.service) && !working(s))
			.map((s) => (was.get(s.service) && s.last_deploy?.status === 'failed' ? `${s.name}: deploy #${s.last_deploy.number} failed.` : `${s.name}: ${stateInfo(s.state).word.toLowerCase()}.`))
			.join(' ');
	}

	/** The lines are an extra: when they cannot be read the page says so, and is there all the same. */
	private async loadLinks(c: AbortController) {
		if (!this.known) return;
		try {
			const out = await runAction<{ links: Link[]; unread: string[]; positions: CardPosition[]; title?: string; description?: string }>('projects.links', { project: this.project }, c.signal);
			if (c !== this.ctrl) return;
			[this.links, this.unread, this.positions, this.linksFailed] = [out.links, out.unread, out.positions, false];
			[this.title, this.description] = [out.title ?? '', out.description ?? ''];
		} catch {
			if (c !== this.ctrl) return;
			[this.links, this.unread, this.linksFailed] = [[], [], true];
			this.positions ??= [];
		}
	}

	/** While something is under way, only the services are read again, and only when the page is visible. */
	private follow() {
		clearTimeout(this.timer);
		if (!this.list.some(working)) return;
		if (Date.now() - this.since >= POLL_LIMIT_MS) {
			this.status = 'Still not ended after 10 minutes, so this page stopped reading. Use Refresh.';
			return;
		}
		const c = this.ctrl!;
		this.timer = setTimeout(async () => {
			if (c !== this.ctrl) return;
			if (document.visibilityState !== 'visible') return; // the return to the tab loads again
			try {
				const all = await listServices(c.signal);
				if (c !== this.ctrl) return;
				const ended = this.ended(all.filter((s) => s.project === this.project));
				if (ended) this.status = ended;
				this.loadedAt = Date.now();
			} catch {
				if (c !== this.ctrl) return;
			}
			this.follow();
		}, EVERY_MS);
	}

	async alert(message: string) {
		this.status = '';
		this.error = message;
		await Promise.resolve();
		this.focusAlert?.();
	}

	stop() {
		this.ctrl?.abort();
		this.ctrl = undefined;
		clearTimeout(this.timer);
	}
}

export const setProject = (ctx: ProjectCtx) => setContext(KEY, ctx);
export const getProject = () => getContext<ProjectCtx>(KEY);
