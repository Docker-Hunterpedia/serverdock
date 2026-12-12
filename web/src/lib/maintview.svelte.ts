// The state shared by the Backups pages and the Updates page (plan 0027 step 4): the system.maintenance read and the one
// way every action runs on them (busy, say, stop, fail). It was the body of the old "Panel backups and updates" page.
import { goto } from '$app/navigation';
import { tick } from 'svelte';
import { ApiError, Cancelled, signedOutReason } from './api';
import { getMaintenance, jobWords, type Maintenance } from './maintenance';
import { mutationMessage } from './services';

export class MaintView {
	m: Maintenance | undefined = $state();
	error: string | null = $state(null);
	links: { id: string; text: string }[] = $state([]);
	status = $state('');
	busy = $state(false);
	/** What the step-up dialog says it is for (set before an action that may ask), and the verb of its button. */
	stepWhy = '';
	stepVerb = 'Confirm';
	/** The page's Alerts component takes focus after an error. */
	focusAlerts: () => void = () => {};
	private ctrl: AbortController | undefined;
	private reloading = false;

	get job() {
		return jobWords(this.m?.update.job);
	}

	abort() {
		this.ctrl?.abort();
	}

	async load(announce = false) {
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		try {
			const out = await getMaintenance(c.signal);
			if (c !== this.ctrl) return;
			this.m = out;
			this.error = null;
			if (announce) this.say(`Updated. ${out.backup.archives.length} ${out.backup.archives.length === 1 ? 'archive' : 'archives'} on this server.${out.update.newer ? ` ServerDock ${out.update.latest} is available.` : ''}`);
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.code === 'network' && this.job?.busy) return this.say('ServerDock is restarting for the update. Use Refresh in a few seconds.');
			await this.fail(e, 'Could not load this page. ');
		}
	}

	say(s: string) {
		this.error = null;
		this.links = [];
		this.status = s;
	}
	async stop(msg: string, l: { id: string; text: string }[] = []) {
		this.status = '';
		this.error = msg;
		this.links = l;
		await tick();
		this.focusAlerts();
	}
	async fail(e: unknown, prefix: string) {
		if (e instanceof Cancelled) return this.say('Nothing was changed: the two-factor check was cancelled.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (e.status === 409 && !this.reloading) {
			this.reloading = true;
			await this.load().finally(() => (this.reloading = false));
		}
		await this.stop(prefix + mutationMessage(e) + (e.status === 409 ? ' Reloaded.' : ''));
	}
	/** Runs one action with the page busy; the result sentence comes from f, a refusal goes to the alert. */
	async run(start: string, f: () => Promise<string | undefined>, prefix: string) {
		if (this.busy) return;
		this.busy = true;
		this.say(start);
		try {
			const s = await f();
			if (s !== undefined) this.say(s);
		} catch (e) {
			await this.fail(e, prefix);
		} finally {
			this.busy = false;
		}
	}
}
