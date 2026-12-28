// The Domains pages' state: the domains of one service (or one domain's service), loaded
// on navigation and by Refresh, and polled ONLY while a domain is "Setting up" and the page
// is visible (plan 0006, UI item 1): every 5 s for the first 2 minutes, then every 15 s, for
// at most 10 minutes, then it stops and says so (the page shows a Refresh button). At most
// ONE timer exists (the wait before the next poll); it is cleared when nothing is setting
// up, when the page is hidden and when the page is destroyed. A poll never moves focus and
// announces one line per state change, through the page's one status region.
import { goto } from '$app/navigation';
import { ApiError, signedOutReason } from './api';
import { changeText, isSettingUp, listDomains, stateMark, type Domain, type DomainList } from './domains';
import { loadErrorMessage } from './services';

export const POLL_FAST_MS = 5_000;
export const POLL_SLOW_MS = 15_000;
/** The first 2 minutes are polled fast. */
export const FAST_FOR_MS = 120_000;
/** Polling stops 10 minutes after it started. */
export const POLL_LIMIT_MS = 600_000;

/** The wait before the next poll, or undefined when the 10 minutes are used up. */
export function pollDelay(elapsedMs: number): number | undefined {
	if (elapsedMs >= POLL_LIMIT_MS) return undefined;
	return elapsedMs < FAST_FOR_MS ? POLL_FAST_MS : POLL_SLOW_MS;
}

/**
 * The pacing shared by the Domains pages and the Panel address page: one timer (the wait before the
 * next load), only while `want()` says something is setting up and the page is visible; 5 s, then 15 s,
 * at most 10 minutes (`stopped`, said once through `onStopped`). A page that became visible loads at once
 * when it has nothing yet (a tab hidden during the first load) or when something is setting up.
 */
export class Poller {
	stopped = $state(false);
	private timer: ReturnType<typeof setTimeout> | undefined;
	private since = 0;
	private visible = true;
	private destroyed = false;
	constructor(
		private run: (announce: boolean, auto: boolean) => Promise<void>,
		private want: () => boolean,
		private empty: () => boolean,
		private onStopped?: () => void,
		/** The wait before the next load, by the time used up; undefined: stop. */
		private delay: (elapsedMs: number) => number | undefined = pollDelay
	) {}
	isVisible = () => this.visible;
	isDestroyed = () => this.destroyed;

	private onVisibility = () => {
		const v = document.visibilityState !== 'hidden';
		if (v === this.visible || this.destroyed) return;
		this.visible = v;
		if (!v) return void this.clear();
		if (this.empty() || (this.want() && !this.stopped)) void this.run(!this.empty(), true);
	};
	start() {
		this.destroyed = false;
		this.since = Date.now();
		this.stopped = false;
		this.visible = typeof document === 'undefined' || document.visibilityState !== 'hidden';
		document.addEventListener('visibilitychange', this.onVisibility);
	}
	/** The page goes away: no timer, no listener. */
	destroy() {
		this.destroyed = true;
		this.clear();
		document.removeEventListener('visibilitychange', this.onVisibility);
	}
	clear() {
		if (this.timer !== undefined) clearTimeout(this.timer);
		this.timer = undefined;
	}
	/** The 10 minutes start again (Refresh, or a change made on the page). */
	restart() {
		this.since = Date.now();
		this.stopped = false;
	}
	/** A load failed after the page had data: stop, so polling does not go on silently. */
	halt() {
		this.clear();
		this.stopped = true;
	}
	/** Called after every load: sets the next timer when it is wanted. */
	schedule() {
		this.clear();
		if (this.destroyed || !this.visible || !this.want() || this.stopped) return;
		const wait = this.delay(Date.now() - this.since);
		if (wait === undefined) {
			this.stopped = true;
			this.onStopped?.();
			return;
		}
		this.timer = setTimeout(() => void this.run(true, true), wait);
	}
}

export class DomainWatch {
	/** The service the list is for ("project/name"); empty for every domain. */
	service = '';
	/** When set, only this domain's changes are announced (the details page). */
	only = '';
	list: DomainList | undefined = $state();
	loading = $state(true);
	/** The last load failed: the page keeps the last good list but says its state is unknown. */
	loadError: string | null = $state(null);
	/** Set by the page: speaks one line in the page's status region. */
	announce: ((text: string) => void) | undefined;
	/**
	 * Set by the page: a failure goes to the page's alert. `focus` is true only for a failed first load; a failed
	 * poll never moves focus (the page keeps the last list and says it may be out of date).
	 */
	fail: ((msg: string, focus: boolean) => void) | undefined;
	/** Set by the page: a load worked again after a failure (the page clears the alert that said so, and only that one). */
	recovered: (() => void) | undefined;
	/** Set by the page: polling gave up after 10 minutes while a domain was still setting up. */
	onStopped: (() => void) | undefined;

	private ctrl: AbortController | undefined;
	private known = new Map<string, string>();
	private poller = new Poller(
		(a, auto) => this.load(a, auto),
		() => this.settingUp,
		() => !this.list,
		() => this.onStopped?.()
	);

	get stopped(): boolean {
		return this.poller.stopped;
	}
	get domains(): Domain[] {
		return this.list?.domains ?? [];
	}
	get settingUp(): boolean {
		return this.domains.some(isSettingUp);
	}

	open(service: string) {
		this.service = service;
		this.known = new Map();
		this.list = undefined;
		this.loadError = null;
		this.poller.start();
		void this.load(false);
	}
	destroy() {
		this.ctrl?.abort();
		this.poller.destroy();
	}
	/** Loads the list now (Refresh, or after an action); the 10 minutes start again. */
	async refresh(announce = false) {
		this.poller.restart();
		await this.load(announce);
	}
	async changed() {
		await this.refresh(false);
	}

	/** `auto` is a load the page started by itself (a timer, the tab becoming visible): it never moves focus. */
	private async load(announceChanges: boolean, auto = false) {
		this.poller.clear();
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		this.loading = true;
		try {
			const out = await listDomains(this.service || undefined, c.signal);
			if (c !== this.ctrl || this.poller.isDestroyed()) return;
			const recovered = this.loadError !== null;
			this.loadError = null;
			this.list = out;
			if (recovered) this.recovered?.();
			const lines: string[] = [];
			for (const d of out.domains) {
				const key = `${d.state}/${d.code ?? ''}`;
				const was = this.known.get(d.name);
				if (was !== undefined && was !== key && announceChanges && (!this.only || this.only === d.name)) lines.push(changeText(d));
				this.known.set(d.name, key);
			}
			if (lines.length) this.announce?.(lines.join(' '));
		} catch (e) {
			if (c !== this.ctrl || this.poller.isDestroyed()) return;
			if (e instanceof ApiError && e.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			const first = this.loadError === null;
			const hadList = !!this.list;
			this.loadError = msg;
			if (first) this.fail?.(msg, !hadList && !auto);
			if (hadList) this.poller.halt(); // the page offers Refresh
			return;
		} finally {
			if (c === this.ctrl) this.loading = false;
		}
		if (c === this.ctrl) this.poller.schedule();
	}
}

/** "● Secure" for a domain as the plain words of its state (no symbol), for names in text. */
export const stateWord = (d: Domain) => stateMark(d).word;
