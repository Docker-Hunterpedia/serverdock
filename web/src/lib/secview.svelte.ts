// The state the Security pages share (plan 0027 step 3): who is signed in, the sessions, the tokens, the panel certificate and
// the one alert of the pages. It was the top of the old single Security page. The layout makes one and the sub-pages read it.
import { goto } from '$app/navigation';
import { tick } from 'svelte';
import { ApiError, Cancelled, NETWORK_MESSAGE, UNREACHABLE, runAction, signedOutReason, type PanelCert, type SessionInfo, type SessionRow, type TokenRow } from './api';
import { panelStatus, type PanelStatus } from './domains';
import { flash } from './flow.svelte';
import { can } from './me.svelte';
import type ConfirmDialog from './ConfirmDialog.svelte';

const AUDIT_WARNING = 'The change went through, but its audit record could not be written. Check the server disk and logs.';

export class SecView {
	info: SessionInfo | undefined = $state();
	sessions: SessionRow[] = $state([]);
	tokens: TokenRow[] = $state([]);
	cert: PanelCert | undefined = $state();
	loaded = $state(false);
	panel: PanelStatus | undefined = $state();
	error: string | null = $state(null);
	links: { id: string; text: string }[] = $state([]);
	status = $state('');
	/** An action that went through but whose audit record was not written is a warning, never plain success. */
	unrecorded = false;
	stepUpVerb = 'Confirm';
	focusAlerts: () => void = () => {};
	/** The layout's one confirm dialog. */
	confirm: ConfirmDialog | undefined;

	get checklist() {
		return this.panel?.checklist && this.panel.checklist.pending ? this.panel.checklist : undefined;
	}
	get others() {
		return this.sessions.filter((s) => !s.current);
	}
	get activeTokens() {
		return this.tokens.filter((t) => !t.revoked && new Date(t.expires_at).getTime() > Date.now()).length;
	}

	async fail(msg: string, l: { id: string; text: string }[] = []) {
		this.error = msg;
		this.links = l;
		await tick();
		this.focusAlerts();
	}
	/** Maps any action error to the page's one alert. */
	async handle(e: unknown): Promise<void> {
		if (e instanceof Cancelled) return;
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (e.code === 'network') return this.fail(NETWORK_MESSAGE);
		return this.fail(e.message);
	}
	auditWarning() {
		this.unrecorded = true;
		void this.fail(AUDIT_WARNING);
	}
	async load() {
		try {
			const [info, s, t, cert] = await Promise.all([
				runAction<SessionInfo>('auth.session_info'),
				runAction<{ sessions: SessionRow[] }>('auth.sessions_list'),
				runAction<{ tokens: TokenRow[] }>('tokens.list'),
				can('system.panel_cert') ? runAction<PanelCert>('system.panel_cert') : undefined
			]);
			this.info = info;
			this.sessions = s.sessions;
			this.tokens = t.tokens;
			this.cert = cert;
			this.loaded = true;
			if (can('panel.status')) this.panel = await panelStatus().catch(() => undefined);
		} catch (e) {
			if (e instanceof ApiError && e.code === 'network') return this.fail(UNREACHABLE);
			await this.handle(e);
		}
	}
	/** Starting an action clears the previous message. */
	begin() {
		this.error = null;
		this.links = [];
		this.unrecorded = false;
	}
	/** Where an action that ends the session carries its audit warning. */
	endSession(reason: string) {
		if (this.unrecorded) flash.audit = 'unrecorded';
		return goto(`/signed-out?reason=${reason}`);
	}
}

/** After a row is removed, focus goes to the next row's action (or the table's section). */
export function focusAfterRemoval(table: string, index: number) {
	return tick().then(() => {
		const buttons = [...document.querySelectorAll<HTMLElement>(`[data-table="${table}"] .row-action`)].filter((b) => b.offsetParent !== null);
		(buttons[index] ?? buttons[buttons.length - 1] ?? document.getElementById(`${table}-heading`))?.focus();
	});
}

/** "Chrome on macOS" from a browser's user agent; anything else (curl/8.7.1) as it is. The full text is the cell's title. */
export function deviceName(ua: string): string {
	const b = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : '';
	const os = /iPhone|iPad|Android|Windows|Mac OS X|Linux/.exec(ua)?.[0];
	return b ? b + (os ? ` on ${os === 'Mac OS X' ? 'macOS' : os}` : '') : ua || 'Unknown device';
}
