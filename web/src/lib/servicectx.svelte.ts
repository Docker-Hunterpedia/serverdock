// What the service detail pages share: the loaded service and its deploys, and the
// page's one error and status message. The detail layout creates it and puts it in
// context; the Deploys and Settings sub-pages read it. Loaded on navigation and by
// Refresh. It asks again by itself only to follow a deploy or a restart that was started
// here, or that a load shows as queued or running: until it ends, while the tab is
// visible, at most 10 minutes (Poller in domainwatch). Without such work nothing runs on
// a timer. Only the end is announced, and focus never moves.
import { goto } from '$app/navigation';
import { getContext, setContext, tick } from 'svelte';
import { ApiError, runAction, signedOutReason } from './api';
import type { components } from './api-types';
import { restartNews } from './processes';
import { Poller } from './domainwatch.svelte';
import { listDeploys, getService, loadErrorMessage, mutationMessage, isUnfinished, type DeployItem, type QueuedDeploy, type Service, cannotStart, stateInfo, MOVED_REASON, LEFT_REASON } from './services';
import { isAdmin } from './me.svelte';
import { alsoStarts, powerEnd, stopNews } from './power';

const KEY = Symbol('service-detail');

export type Runtime = components['schemas']['ServicesRuntimeOutput'];

/** The wait before a follow asks again: 2 s at first, 10 s after a minute; undefined after 10 minutes. */
export const followDelay = (ms: number) => (ms >= 600_000 ? undefined : ms < 10_000 ? 2000 : ms < 30_000 ? 4000 : ms < 60_000 ? 6000 : 10_000);
/** How a followed piece of work ended, in one sentence. */
type End = { text: string; failed: boolean };

export class ServiceCtx {
	project = $state('');
	name = $state('');
	service: Service | undefined = $state();
	deploys: DeployItem[] | undefined = $state();
	loading = $state(true);
	/** services.runtime (plan 0020 D2): read when the service loads and on Refresh, never on a timer. */
	runtime: Runtime | undefined = $state();
	runtimeFailed = $state(false);
	/** The last load failed: the cards say "status unknown" (the last good service stays so the forms keep their input). */
	loadError: string | null = $state(null);
	notFound = $state(false);
	/** The page's alert and status text (actions report here; focus goes to the alert on a failure). */
	error: string | null = $state(null);
	links: { id: string; text: string }[] = $state([]);
	status = $state('');
	/** One action at a time on this service (a request is in flight). */
	busy = $state(false);
	/** Set by the layout: the Redeploy button's own action, with its dialog, for a card that offers it too. */
	redeploy: (() => void) | undefined;
	/** Set by the layout: Stop (with its question) and Start, for a card that offers them too. */
	stop: (() => void) | undefined;
	start: (() => void) | undefined;
	/** Set by the layout: the question of a deploy lock, or of lifting the one that is on. */
	askLock: (() => void) | undefined;
	/** Set by the layout: moves focus to the alert region. */
	focusAlert: (() => void) | undefined;
	/** Set by a sub-page that has its own data (Domains): the toolbar's Refresh asks it to reload too. */
	extraRefresh: (() => void) | undefined;
	private ctrl: AbortController | undefined;
	/** A restart was queued from this page and its end has not been said yet. */
	restartQueued = false;

	/** The deploy and the restart being followed. */
	private followed: number | undefined;
	private restarting = false;
	/** A Stop or a Start is under way (plan 0052). */
	private powering = false;
	private polling = false;
	private failures = $state(0);
	private toldStop = { start: false, over: false };
	private followCtrl: AbortController | undefined;
	private poller: Poller = new Poller(
		() => this.poll(),
		() => this.following,
		() => false,
		() => this.say(`Not following any more: ${this.followedWords} is not finished. Use Refresh to see how it goes.`),
		followDelay
	);
	private get following() {
		return this.followed !== undefined || this.restarting || this.powering;
	}
	private get followedWords() {
		return this.followed !== undefined ? `deploy #${this.followed}` : this.restarting ? 'the restart' : 'the Stop or Start';
	}
	/** The last answer may be old: the page asks no more, or could not. No count is shown then. */
	get stale() {
		return this.poller.stopped || this.failures > 0 || !!this.loadError;
	}
	/** Says the start of a stop and that its time is over, when the status line is free for it. */
	private tellStop(s: Service | undefined) {
		// Under an alert the news is not used up.
		if (this.error && s?.state === 'stopping') return;
		const news = stopNews(this.ref, s, this.toldStop);
		if (news) this.status = news;
	}
	/** Following was given up (10 minutes, or no answer): the page says to use Refresh. */
	get followStopped() {
		return this.poller.stopped;
	}

	/** Follows work that is queued or running, until the server says how it ended. */
	follow(work: { deploy?: number; restart?: boolean; power?: boolean }) {
		const idle = !this.following;
		if (work.deploy !== undefined) this.followed = work.deploy;
		if (work.restart) this.restarting = true;
		if (work.power) this.powering = true;
		this.arm(idle);
	}
	private arm(start: boolean) {
		this.failures = 0;
		if (start) this.poller.start();
		else this.poller.restart();
		this.poller.schedule();
	}

	stopFollow() {
		this.followCtrl?.abort();
		this.poller.destroy();
		this.poller.restart();
		this.followed = undefined;
		this.restarting = false;
		this.powering = false;
	}

	/** The end of a Stop or a Start, only from the state the server says. */
	private powerEnd(s: Service | undefined): End | undefined {
		if (!this.powering || !s) return;
		const end = powerEnd(s, stateInfo(s.state).word);
		if (end) this.powering = false;
		return end;
	}

	/** The end of the followed deploy, when the history shows one. A replaced deploy is followed to its replacement. */
	private deployEnd(deploys: DeployItem[] | undefined): End | undefined {
		let d = deploys?.find((x) => x.number === this.followed);
		while (d?.status === 'superseded' && d.superseded_by) {
			this.followed = d.superseded_by;
			d = deploys?.find((x) => x.number === this.followed);
		}
		if (!d || isUnfinished(d.status)) return;
		this.followed = undefined;
		const n = `Deploy #${d.number}`;
		if (d.status === 'succeeded') {
			// Its containers replace the ones a restart was for.
			this.restarting = this.restartQueued = false;
			return { text: d.active ? `${n} is live.` : `${n} succeeded and is not the live version now.`, failed: false };
		}
		const why = d.reason ? `: ${d.reason.replace(/[.\s]+$/, '')}` : '';
		if (d.status === 'failed') return { text: `${n} failed${why}.`, failed: true };
		return { text: `${n} ${d.status === 'cancelled' ? 'was cancelled' : 'did not run to its end'}${why}.`, failed: false };
	}

	/** The end of the followed restart, only from the server's record of it (see restartNews). */
	private restartEnd(s: Service | undefined): End | undefined {
		if (!this.restarting || !s || s.restart || !s.last_restart) return;
		this.restarting = this.restartQueued = false;
		if (s.last_restart.state === 'succeeded') return { text: 'Restart finished.', failed: false };
		return { text: restartNews({ restart: { container: 0, of: 0 } }, s).trim(), failed: true };
	}

	/** One look at the followed work. No two run at once. */
	private async poll() {
		if (this.polling) return;
		// A load is on its way: it brings the same, newer.
		if (this.loading) return this.poller.schedule();
		this.polling = true;
		const c = (this.followCtrl = new AbortController());
		const signal = AbortSignal.any([c.signal, AbortSignal.timeout(8000)]);
		const ref = this.ref;
		const before = { s: this.service, d: this.deploys };
		try {
			const deploys = this.followed === undefined ? undefined : await listDeploys(ref, signal);
			const ended = !!deploys && !deploys.some((d) => isUnfinished(d.status) && d.number >= this.followed!);
			const s = this.restarting || this.powering || ended ? await getService(ref, signal) : undefined;
			if (c.signal.aborted) return;
			this.failures = 0;
			// Something else read or saved the service meanwhile: what was asked here may be older.
			if (this.service !== before.s || this.deploys !== before.d) return;
			// Only a change is put on the page, so nothing on it is redrawn for the same answer.
			if (s && JSON.stringify(s) !== JSON.stringify(this.service)) this.service = s;
			if (deploys && JSON.stringify(deploys) !== JSON.stringify(this.deploys)) this.deploys = deploys;
			const ends = [this.deployEnd(deploys), this.restartEnd(s), this.powerEnd(s)].filter((e) => !!e);
			// Also when the work ends: the next stop on this page is news again.
			if (s) this.tellStop(s);
			if (!ends.length) return;
			if (this.ctrl) void this.loadRuntime(this.ctrl, ref, !!this.live);
			const text = ends.map((e) => e.text).join(' ');
			// Without moving focus, and without taking away an alert the person still reads.
			if (ends.some((e) => e.failed) && !this.error) {
				this.status = '';
				this.links = [];
				this.error = text;
			} else this.status = text;
		} catch (e) {
			if (c.signal.aborted) return;
			if (e instanceof ApiError && e.status === 401) {
				this.stopFollow();
				return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			}
			if (e instanceof ApiError && e.status === 404) return this.stopFollow();
			if (++this.failures >= 3) {
				this.poller.halt();
				this.status = `Status unknown: could not ask how ${this.followedWords} goes. Use Refresh to see.`;
			}
		} finally {
			this.polling = false;
			if (!c.signal.aborted) {
				if (!this.following) this.poller.destroy();
				else if (!this.poller.stopped) this.poller.schedule();
			}
		}
	}

	get ref() {
		return `${this.project}/${this.name}`;
	}
	/** The live deploy, from the history. */
	get live(): DeployItem | undefined {
		return this.deploys?.find((d) => d.active);
	}

	async load(announce = false) {
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		const ref = this.ref;
		this.loading = true;
		this.loadError = null;
		this.notFound = false;
		if (announce) this.status = 'Refreshing…';
		try {
			const [s, d] = await Promise.all([getService(ref, c.signal), listDeploys(ref, c.signal)]);
			if (c !== this.ctrl) return;
			// A restart queued here is told even when no Refresh saw it running.
			const before = this.restartQueued && !s.restart && s.last_restart ? { restart: { container: 0, of: 0 } } : this.service;
			const news = announce ? restartNews(before, s) : '';
			if (announce && s.last_restart) this.restartQueued = false;
			this.service = s;
			this.deploys = d;
			void this.loadRuntime(c, ref, !!d.find((x) => x.active));
			let ended = '';
			if (announce) {
				const end = this.deployEnd(d);
				if (end) ended = ` ${end.text}`;
				if (s.last_restart && !s.restart) this.restarting = false;
				const power = this.powerEnd(s);
				if (power) ended += ` ${power.text}`;
				this.status = `Updated.${news}${ended}`;
				if (this.following) this.arm(false);
				else this.poller.destroy();
			}
			// Work that is already queued or running is followed as well.
			const open = d.filter((x) => isUnfinished(x.status)).map((x) => x.number);
			const deploy = open.length ? Math.max(...open) : undefined;
			const newDeploy = deploy !== undefined && deploy !== this.followed;
			const newRestart = !!s.restart && !this.restarting;
			const newPower = (s.state === 'stopping' || s.state === 'starting') && !this.powering;
			if (newDeploy || newRestart || newPower) this.follow({ deploy, restart: newRestart, power: newPower });
			this.tellStop(s);
		} catch (e) {
			if (c !== this.ctrl) return;
			this.status = '';
			if (e instanceof ApiError && e.status === 404) {
				this.notFound = true;
				this.service = undefined;
				this.deploys = undefined;
				return;
			}
			const msg = await loadErrorMessage(e);
			if (msg === undefined) return;
			this.loadError = msg;
			this.error = msg;
			await tick();
			this.focusAlert?.();
		} finally {
			if (c === this.ctrl) this.loading = false;
		}
	}

	/** One read of CPU, memory, uptime and the container names; only with a live version. A failure says unknown. */
	private async loadRuntime(c: AbortController, ref: string, hasLive: boolean) {
		if (!hasLive) {
			this.runtime = undefined;
			this.runtimeFailed = false;
			return;
		}
		try {
			const r = await runAction<Runtime>('services.runtime', { service: ref }, c.signal);
			if (c !== this.ctrl) return;
			this.runtime = r;
			this.runtimeFailed = false;
		} catch {
			if (c !== this.ctrl) return;
			this.runtime = undefined;
			this.runtimeFailed = true;
		}
	}

	abort() {
		this.ctrl?.abort();
		this.stopFollow();
	}

	/** False (and a spoken reason) when another action on this service is still running. */
	idle(): boolean {
		if (this.busy) this.say('Another action is running. Try again when it finishes.');
		return !this.busy;
	}
	/** Bumped when another service is opened: a request that started for the old one must not free the new one's lock. */
	generation = 0;
	/**
	 * Starts an action; `label` ("Restarting…") goes to the status region while the
	 * request runs. Returns the function that ends it (null when another action runs).
	 */
	begin(label: string): (() => void) | null {
		if (!this.idle()) return null;
		this.busy = true;
		const gen = this.generation;
		this.say(label);
		return () => {
			if (this.generation === gen) this.busy = false;
		};
	}

	say(message: string) {
		this.error = null;
		this.links = [];
		this.status = message;
	}

	/** Shows a failure in the alert region; a 401 goes to the Signed-out screen. */
	async fail(e: unknown, links: { id: string; text: string }[] = []) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) {
			await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			return;
		}
		await this.alert(mutationMessage(e), links);
	}

	async alert(message: string, links: { id: string; text: string }[] = []) {
		this.status = '';
		this.error = message;
		this.links = links;
		await tick();
		this.focusAlert?.();
	}

	/**
	 * "Deploy now" after a save (variables, limits, storage): a redeploy when something is live (it reuses the live image with
	 * the saved settings), the first deploy otherwise. It is queued, not done: the message says so.
	 */
	/** Why nothing of the app is changed to run here: it was moved away, or a failed move left it; '' when it may be. */
	get changeRefusal() {
		if (this.service?.state === 'moved') return MOVED_REASON;
		return this.service?.move_left ? LEFT_REASON : '';
	}

	get noStart() {
		return cannotStart(this.service, isAdmin());
	}

	async deployNow() {
		const live = this.live;
		const ref = this.ref;
		const build = !live && !!this.service?.git; // a git service with nothing live: the first deploy is a build (services.deploy is refused)
		const end = this.begin(live ? 'Redeploy request sent, waiting for the answer…' : build ? 'Build request sent, waiting for the answer…' : 'Deploy request sent, waiting for the answer…');
		if (!end) return;
		try {
			if (build) {
				const b = await runAction<{ build: number }>('builds.start', { service: ref });
				if (this.ref !== ref) return;
				await this.load(false);
				if (this.ref === ref) this.say([`Build #${b.build} queued. It builds, then deploys. See the Builds tab for its log.`, ...alsoStarts(this.service)].join(' '));
				return;
			}
			const out = await runAction<QueuedDeploy>(live ? 'services.redeploy' : 'services.deploy', { service: ref });
			if (this.ref !== ref) return;
			await this.load(false);
			if (this.ref !== ref) return;
			this.say([queuedMessage(live ? 'Redeploy' : 'Deploy', out), ...alsoStarts(this.service)].join(' '));
			this.follow({ deploy: out.deploy });
		} catch (e) {
			if (this.ref === ref) await this.fail(e);
		} finally {
			end();
		}
	}

	clearMessages() {
		this.error = null;
		this.links = [];
		this.status = '';
	}
}

export const provideService = (c: ServiceCtx) => setContext(KEY, c);
export const useService = () => getContext<ServiceCtx>(KEY);

/** The sentence after a deploy, redeploy or rollback was queued (it is queued, not done). */
export function queuedMessage(what: string, q: { deploy: number; superseded?: number }): string {
	return `${what} queued as deploy #${q.deploy}.${q.superseded ? ` It replaced queued deploy #${q.superseded}.` : ''} It runs in the background, and this page follows it.`;
}
