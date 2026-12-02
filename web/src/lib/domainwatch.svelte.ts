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

export class DomainWatch {
	/** The service the list is for ("project/name"); empty for every domain. */
	service = '';
	/** When set, only this domain's changes are announced (the details page). */
	only = '';
	list: DomainList | undefined = $state();
	loading = $state(true);
	/** The last load failed: the page keeps the last good list but says its state is unknown. */
	loadError: string | null = $state(null);
	/** Polling gave up after 10 minutes while a domain was still setting up. */
	stopped = $state(false);
	/** Set by the page: speaks one line in the page's status region. */
	announce: ((text: string) => void) | undefined;
	/** Set by the page: the failure goes to the page's alert (focus moves there). */
	fail: ((msg: string) => void) | undefined;

	private timer: ReturnType<typeof setTimeout> | undefined;
	private ctrl: AbortController | undefined;
	private since = 0;
	private visible = true;
	private destroyed = false;
	private known = new Map<string, string>();

	get domains(): Domain[] {
		return this.list?.domains ?? [];
	}
	get settingUp(): boolean {
		return this.domains.some(isSettingUp);
	}

	private onVisibility = () => {
		const v = document.visibilityState !== 'hidden';
		if (v === this.visible || this.destroyed) return;
		this.visible = v;
		if (!v) {
			this.clear();
			this.ctrl?.abort();
			return;
		}
		// Visible again: ask once now (what changed while hidden is announced), then carry on.
		if (this.settingUp && !this.stopped) void this.load(true);
	};

	open(service: string) {
		this.service = service;
		this.destroyed = false;
		this.since = Date.now();
		this.stopped = false;
		this.known = new Map();
		this.visible = typeof document === 'undefined' || document.visibilityState !== 'hidden';
		document.addEventListener('visibilitychange', this.onVisibility);
		void this.load(false);
	}

	destroy() {
		this.destroyed = true;
		this.clear();
		this.ctrl?.abort();
		document.removeEventListener('visibilitychange', this.onVisibility);
	}

	private clear() {
		if (this.timer !== undefined) clearTimeout(this.timer);
		this.timer = undefined;
	}

	/** Loads the list now (Refresh, or after an action); the 10 minutes start again. */
	async refresh(announce = false) {
		this.since = Date.now();
		this.stopped = false;
		await this.load(announce);
	}

	/** A change was made on this page: ask again now and keep watching for 10 minutes. */
	async changed() {
		await this.refresh(false);
	}

	private async load(announceChanges: boolean) {
		this.clear();
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		this.loading = true;
		try {
			const out = await listDomains(this.service || undefined, c.signal);
			if (c !== this.ctrl || this.destroyed) return;
			this.loadError = null;
			this.list = out;
			// One line per domain whose state changed since the last list this page had.
			const lines: string[] = [];
			for (const d of out.domains) {
				const key = `${d.state}/${d.code ?? ''}`;
				const was = this.known.get(d.name);
				if (was !== undefined && was !== key && announceChanges && (!this.only || this.only === d.name)) lines.push(changeText(d));
				this.known.set(d.name, key);
			}
			if (lines.length) this.announce?.(lines.join(' '));
		} catch (e) {
			if (c !== this.ctrl || this.destroyed) return;
			if (e instanceof ApiError && e.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			const first = this.loadError === null;
			this.loadError = msg;
			if (first) this.fail?.(msg); // one alert for the first failure, not one per poll
		} finally {
			if (c === this.ctrl) this.loading = false;
		}
		if (c === this.ctrl) this.schedule();
	}

	private schedule() {
		this.clear();
		if (this.destroyed || !this.visible || !this.settingUp) return;
		const wait = pollDelay(Date.now() - this.since);
		if (wait === undefined) {
			this.stopped = true;
			return;
		}
		this.timer = setTimeout(() => void this.load(true), wait);
	}
}

/** "● Secure" for a domain as the plain words of its state (no symbol), for names in text. */
export const stateWord = (d: Domain) => stateMark(d).word;
