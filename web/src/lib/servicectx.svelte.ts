// What the service detail pages share: the loaded service and its deploys, and the
// page's one error and status message. The detail layout creates it and puts it in
// context; the Deploys and Settings sub-pages read it. Loaded on navigation and by
// Refresh; nothing here polls and nothing runs on a timer.
import { goto } from '$app/navigation';
import { getContext, setContext, tick } from 'svelte';
import { ApiError, Cancelled, runAction, signedOutReason, withStepUp } from './api';
import type { components } from './api-types';
import { restartNews } from './processes';
import { listDeploys, getService, loadErrorMessage, mutationMessage, type DeployItem, type QueuedDeploy, type Service, cannotStart, MOVED_REASON, LEFT_REASON } from './services';
import { isAdmin } from './me.svelte';

const KEY = Symbol('service-detail');

export type Runtime = components['schemas']['ServicesRuntimeOutput'];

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
	/** Set by the layout: moves focus to the alert region. */
	focusAlert: (() => void) | undefined;
	/** Set by a sub-page that has its own data (Domains): the toolbar's Refresh asks it to reload too. */
	extraRefresh: (() => void) | undefined;
	private ctrl: AbortController | undefined;
	/** A restart was queued from this page and its end has not been said yet. */
	restartQueued = false;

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
			if (announce) this.status = `Updated.${news}`;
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
		if (e instanceof Cancelled) {
			this.say('Cancelled. Nothing was changed.');
			return;
		}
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
				const b = await withStepUp(() => runAction<{ build: number }>('builds.start', { service: ref }), `to build and deploy ${ref}`, 'Build and deploy');
				if (this.ref !== ref) return;
				await this.load(false);
				if (this.ref === ref) this.say(`Build #${b.build} queued. It builds, then deploys. See the Builds tab for its log.`);
				return;
			}
			const out = await runAction<QueuedDeploy>(live ? 'services.redeploy' : 'services.deploy', { service: ref });
			if (this.ref !== ref) return;
			await this.load(false);
			if (this.ref === ref) this.say(queuedMessage(live ? 'Redeploy' : 'Deploy', out));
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
	return `${what} queued as deploy #${q.deploy}.${q.superseded ? ` It replaced queued deploy #${q.superseded}.` : ''} It runs in the background: use Refresh to see how it goes.`;
}
