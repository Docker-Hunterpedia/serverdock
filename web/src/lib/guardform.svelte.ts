// The settings of one app's protection as a page edits them: shared by Protection and Requests,
// which each save the whole of it with guard.set. What was typed and not saved survives a reload,
// and what somebody else changed meanwhile is listed.
import { goto } from '$app/navigation';
import { ApiError, Cancelled, signedOutReason, unknownOutcome } from './api';
import { consoleOff, focusStatus, getGuard, guardChange, lost, merge, stateSentence, toForm, toSettings, FIELD_LABELS, type Form, type Guard } from './guard';
import { loadErrorMessage } from './services';
import type { ServiceCtx } from './servicectx.svelte';

export class GuardForm {
	guard: Guard | undefined = $state();
	form: Form | undefined = $state();
	base: Form | undefined = $state();
	failed = $state(false);
	changes: string[] = $state([]);
	bad: { field: keyof Form; error: string } | undefined = $state();
	busy = $state(false);
	/** Asks before a save that would switch protection on again (`shield off`). */
	askSwitchOn: (() => Promise<boolean | undefined>) | undefined;
	private ref = '';
	private ctrl: AbortController | undefined;

	constructor(private ctx: ServiceCtx) {}

	/** Another service: forget everything that belonged to the old one. */
	open(ref: string) {
		this.ref = ref;
		this.guard = this.form = this.base = this.bad = undefined;
		this.changes = [];
		this.failed = this.busy = false;
		return this.load();
	}
	abort() {
		this.ctrl?.abort();
	}

	async load(): Promise<boolean> {
		this.ctrl?.abort();
		const c = (this.ctrl = new AbortController());
		try {
			const g = await getGuard(this.ref, c.signal);
			if (c !== this.ctrl) return false;
			const theirs = toForm(g.settings!);
			if (this.base && this.form) {
				const m = merge(this.base, $state.snapshot(this.form), theirs);
				this.form = m.form;
				this.changes = m.changes;
			} else this.form = { ...theirs };
			this.base = theirs;
			this.guard = g;
			this.failed = false;
			return true;
		} catch (e) {
			const msg = c === this.ctrl ? await loadErrorMessage(e) : undefined;
			if (msg === undefined) return false;
			this.failed = true;
			await this.ctx.alert(`Could not load the protection. ${msg}`);
			return false;
		}
	}

	/** After a change: the server's answer is loaded before anything is claimed about the state. */
	saved = async (message: string) => {
		if ((await this.load()) && this.guard) this.ctx.say(message ? `${message} Protection: ${stateSentence(this.guard.status)}` : '');
		else if (message) this.ctx.say(`${message} The state could not be loaded: use Refresh.`);
	};

	async save(more: { skip_watch?: boolean } = {}): Promise<boolean> {
		if (this.busy || !this.form || !this.guard) return false;
		// what is sent is kept: what is typed while the answer is awaited stays
		const sent = $state.snapshot(this.form);
		const settings = toSettings(sent);
		if ('field' in settings) {
			this.bad = settings;
			await this.ctx.alert(settings.error, [{ id: `g-${settings.field}`, text: FIELD_LABELS[settings.field] }]);
			return false;
		}
		this.bad = undefined;
		if (consoleOff(this.guard.status)) {
			this.busy = true;
			const yes = await this.askSwitchOn?.();
			this.busy = false;
			if (!yes) {
				this.ctx.say('Nothing was saved. The protection stays off.');
				return false;
			}
		}
		const service = this.ref;
		this.busy = true;
		this.ctx.say('Saving, waiting for the answer…');
		try {
			const out = await guardChange<{ version: number; notice?: string }>('guard.set', { service, version: this.guard.version, settings, ...more }, `to change the protection of ${service}`, 'Save');
			if (service !== this.ref) return false;
			this.base = sent;
			await this.saved(`Saved.${out.notice ? ` ${out.notice}` : ''}`);
			// the server's form of what was sent is nobody else's change
			if (this.guard?.version === out.version) this.changes = [];
			await focusStatus();
			return true;
		} catch (e) {
			if (service !== this.ref) return false;
			if (e instanceof Cancelled) this.ctx.say('Cancelled. Nothing was changed.');
			else if (!(e instanceof ApiError)) throw e;
			else if (e.status === 401) await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			else if (e.code === 'guard_changed') {
				if (await this.load()) await this.ctx.alert('The protection was changed meanwhile. Nothing was saved. Your input is kept: check the changes below and save again.');
			} else if (lost(e)) {
				await this.load();
				await this.ctx.alert(unknownOutcome('the state above shows what the server confirmed; check the fields before saving again'));
			} else await this.ctx.alert(`Nothing was saved: ${e.message}`);
			return false;
		} finally {
			this.busy = false;
		}
	}
}
