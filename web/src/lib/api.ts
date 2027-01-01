import type { operations } from './api-types';
// The client API layer: same-origin fetch, JSON, the CSRF header on unsafe
// methods, the error envelope as typed errors. A 401 means the session is gone
// (the caller shows the Signed-out screen); a 403 "mfa_required" is surfaced as a
// typed error for the step-up dialog (step 13). Nothing here logs request bodies.

export type SystemInfo = {
	version: string;
	uptime_seconds: number;
	rss_bytes?: number; // left out when the server could not read it (plan 0016 D8)
	cpu_seconds: number;
	goroutines: number;
	audit_head: string;
	audit_rows: number;
};

export type Session = {
	user: { id: number; username: string };
	csrf: string;
	public_id: string;
	/** "admin" or "member" (plan 0039). */
	role?: string;
	/** For a member only: the actions they may run. */
	may?: string[];
};

/** For a page that only reads. */
export const UNREACHABLE = 'Could not reach the server.';
/** A change whose answer did not arrive: it may have been made all the same. `check` says how to see. */
export const unknownOutcome = (check: string) => `${UNREACHABLE} The request may or may not have gone through: ${check}.`;
export const NETWORK_MESSAGE = unknownOutcome('check before trying again');
/** Signing in: trying again is the check. */
export const SIGN_IN_UNREACHABLE = `${UNREACHABLE} Try again.`;

/** Ends a request the server never answers, for a dialog that stays open while it runs: it then counts as a lost answer. */
export function giveUpAfter(ms: number): AbortSignal {
	const c = new AbortController();
	setTimeout(() => c.abort(new DOMException('no answer', 'TimeoutError')), ms);
	return c.signal;
}

export class ApiError extends Error {
	sent?: Sent;
	constructor(
		readonly status: number,
		readonly code: string,
		message: string,
		readonly retryAfter?: number,
		readonly triesLeft?: number,
		readonly failuresLeft?: number,
		/** The panel's secure address, on a refused sign-in (403 sign_in_elsewhere). */
		readonly signInUrl?: string,
		/** The list the refusal asks about (409 names_covered). */
		readonly names?: string[]
	) {
		super(message);
		this.name = 'ApiError';
	}
	get signedOut(): boolean {
		return this.status === 401;
	}
	get needsStepUp(): boolean {
		return this.status === 403 && this.code === 'mfa_required';
	}
}

/** The Signed-out screen's reason for a 401 error code (anything unknown is "ended"). */
export function signedOutReason(code: string | undefined): string {
	switch (code) {
		case 'idle_expired':
			return 'idle';
		case 'absolute_expired':
			return 'expired';
		case 'revoked':
			return 'revoked';
		default:
			return 'ended';
	}
}

let csrf = '';

// Who is signed in changes in this file only: the token is one per session. What was started for one session listens
// here and forgets it.
const sessionEnds: ((signedOutHere: boolean) => void)[] = [];
export const onSessionEnd = (fn: (signedOutHere: boolean) => void) => void sessionEnds.push(fn);
const sessionEnded = (signedOutHere = false) => sessionEnds.forEach((fn) => fn(signedOutHere));
function setCsrf(next: string) {
	const another = csrf !== '' && next !== csrf;
	csrf = next;
	if (another) sessionEnded();
}

export const hasSession = () => csrf !== '';

/** What a request refused for want of a code had sent. */
type Sent = { to: string; body?: string; confirm?: string };
/** Set while withStepUp asks again: that request then sends this, not what the form shows by now. */
let again: Sent | undefined;

type Options = { signal?: AbortSignal; body?: unknown; confirm?: string; dryRun?: boolean };

async function call<T>(method: string, path: string, opts: Options = {}): Promise<T> {
	const to = `${method} ${path}${opts.dryRun ? ' dry' : ''}`;
	const before = again?.to === to ? again : undefined;
	if (before) again = undefined;
	const sent: Sent = before ?? { to, body: method === 'GET' ? undefined : JSON.stringify(opts.body ?? {}), confirm: opts.confirm };
	const headers: Record<string, string> = { Accept: 'application/json' };
	if (method !== 'GET') {
		headers['Content-Type'] = 'application/json';
		if (csrf) headers['X-SD-CSRF'] = csrf;
		if (sent.confirm) headers['SD-Confirm'] = sent.confirm;
		if (opts.dryRun) headers['SD-Dry-Run'] = '1';
	}
	let res: Response;
	const mine = csrf; // whose request this is
	try {
		res = await fetch(path, {
			method,
			headers,
			credentials: 'same-origin',
			signal: opts.signal,
			body: sent.body
		});
	} catch (e) {
		throw lostAnswer(e, opts.signal);
	}
	if (!res.ok) {
		// A late 401 of a session that is over says nothing about the one there is now.
		if (res.status === 401 && csrf === mine) setCsrf('');
		let code = 'error';
		let message = res.statusText;
		let triesLeft: number | undefined;
		let failuresLeft: number | undefined;
		let signInUrl: string | undefined;
		let names: string[] | undefined;
		try {
			const env = (await res.json()) as { error?: { code?: string; message?: string }; tries_left?: number; failures_left?: number; sign_in_url?: string; names?: unknown };
			names = Array.isArray(env.names) ? env.names.filter((n): n is string => typeof n === 'string') : undefined;
			code = env.error?.code ?? code;
			message = env.error?.message ?? message;
			triesLeft = typeof env.tries_left === 'number' ? env.tries_left : undefined;
			failuresLeft = typeof env.failures_left === 'number' ? env.failures_left : undefined;
			signInUrl = typeof env.sign_in_url === 'string' && /^https:\/\/[a-z0-9.-]+(:\d+)?$/i.test(env.sign_in_url) ? env.sign_in_url : undefined;
		} catch {
			/* not JSON: keep the status text */
		}
		const ra = Number(res.headers.get('Retry-After'));
		const err = new ApiError(res.status, code, message, Number.isFinite(ra) && ra > 0 ? ra : undefined, triesLeft, failuresLeft, signInUrl, names);
		if (err.needsStepUp) err.sent = sent;
		throw err;
	}
	try {
		return (await res.json()) as T;
	} catch (e) {
		throw e instanceof SyntaxError ? e : lostAnswer(e, opts.signal);
	}
}

/**
 * What a request that got no answer throws: the caller's own cancel as it is, anything else as a network error.
 * Safari rejects with a plain AbortError whatever the reason, so giveUpAfter's end is read from the signal.
 */
function lostAnswer(e: unknown, signal?: AbortSignal) {
	if (e instanceof DOMException && e.name === 'AbortError' && signal?.reason?.name !== 'TimeoutError') return e;
	return new ApiError(0, 'network', NETWORK_MESSAGE);
}

/** The signed-in session; also learns the CSRF token. Throws ApiError (401 = signed out). */
export async function getSession(): Promise<Session> {
	const s = await call<Session>('GET', '/api/v1/auth/session');
	setCsrf(s.csrf);
	return s;
}

/** Runs a registered action (POST /api/v1/actions/{name}). */
let onAudit: (() => void) | undefined;
/** The page registers a handler for outcomes the server did not write to the audit log. */
export function setAuditHandler(fn: (() => void) | undefined) {
	onAudit = fn;
}

/** The input of every action, as the API describes it: a required field left out fails the type check. */
type Inputs = { [N in keyof operations]: operations[N] extends { requestBody: { content: { 'application/json': infer I } } } ? I : never };
/** The two the API document does not describe: their input is not checked. */
export type ActionName = keyof Inputs | 'housekeeping.disk' | 'settings.summary';
export type ActionInput<N extends ActionName> = N extends keyof Inputs ? Inputs[N] : object;
/** The arguments of one action; the input may be left out where no field of it is required. */
export type ActionCall = {
	[N in ActionName]: Record<never, never> extends ActionInput<N> ? [name: N, input?: ActionInput<N>, signal?: AbortSignal, confirm?: string] : [name: N, input: ActionInput<N>, signal?: AbortSignal, confirm?: string];
}[ActionName];
/** For a function that passes a name and its input on: it takes them as `<N>(name: N, input: ActionInput<N>)`. */
export const actionCall = <N extends ActionName>(name: N, input: ActionInput<N>, signal?: AbortSignal, confirm?: string) => [name, input, signal, confirm] as unknown as ActionCall;

/** Runs a registered action (POST /api/v1/actions/{name}). An unrecorded audit outcome is never plain success: the registered handler is told. */
export async function runAction<T>(...[name, input = {}, signal, confirm]: ActionCall): Promise<T> {
	const res = await call<{ data: T; audit?: string }>('POST', `/api/v1/actions/${encodeURIComponent(name)}`, { body: input, signal, confirm });
	if (res.audit === 'unrecorded') onAudit?.();
	return res.data;
}

/** The same action run dry: every check, no change; the answer says what would happen. */
export async function planAction(...[name, input = {}, signal]: ActionCall): Promise<{ summary: string; steps?: string[] | null }> {
	return (await call<{ plan: { summary: string; steps?: string[] | null } }>('POST', `/api/v1/actions/${encodeURIComponent(name)}`, { body: input, signal, dryRun: true })).plan;
}

/** Sends a state backup to the id state.upload_begin gave (plan 0054): the body is the file, so it is not an action. XHR, because
 *  fetch does not say how much of a body has gone. */
export function putStateArchive(id: string, file: File, signal: AbortSignal, onprogress: (sent: number) => void): Promise<void> {
	return new Promise((resolve, reject) => {
		const xhr = new XMLHttpRequest();
		const cancelled = () => reject(new DOMException('cancelled', 'AbortError'));
		if (signal.aborted) return cancelled();
		signal.addEventListener('abort', () => xhr.abort());
		xhr.upload.onprogress = (e) => onprogress(e.loaded);
		xhr.onabort = cancelled;
		xhr.onerror = () => reject(new ApiError(0, 'network', NETWORK_MESSAGE));
		xhr.onload = () => {
			let env: { id?: string; error?: { code?: string; message?: string } } = {};
			try {
				env = JSON.parse(xhr.responseText) as typeof env;
			} catch {
				/* not JSON: keep the status text */
			}
			if (xhr.status >= 200 && xhr.status < 300) {
				// Only ServerDock's own answer counts: a page from something in between is not the file arriving.
				if (env.id === id) return resolve();
				return reject(new ApiError(xhr.status, 'error', 'the file did not arrive: the answer was not from ServerDock. Upload it again'));
			}
			// Something in between answered: its status text is empty over HTTP/2.
			reject(new ApiError(xhr.status, env.error?.code ?? 'error', env.error?.message ?? `the upload failed (HTTP ${xhr.status}). Try again`));
		};
		xhr.open('PUT', `/api/v1/state-archive/${encodeURIComponent(id)}`);
		xhr.setRequestHeader('Accept', 'application/json');
		xhr.setRequestHeader('X-SD-CSRF', csrf);
		xhr.send(file);
	});
}

export const systemInfo = (signal?: AbortSignal) => runAction<SystemInfo>('system.info', {}, signal);

// ---- first run and sign-in (public routes) ------------------------------------

export type SetupStatus = {
	setup_required: boolean;
	/** True only on the panel domain: passkey sign-in can be offered there (plan 0013). */
	passkey_sign_in?: boolean;
	server_time: string;
	token_file?: string;
	token_expires_at?: string;
};
export type Enrollment = { enrollment_id: string; secret: string; otpauth_uri: string };
export type Notice = { totp_failures?: number; last_failure_at?: number; last_failure_ip?: string };
export type SignedIn = { username: string; csrf: string; notice?: Notice; audit?: string; recovery_codes?: string[] };

export const setupStatus = () => call<SetupStatus>('GET', '/api/v1/setup/status');

export const setupEnroll = (token: string, username: string) =>
	call<Enrollment>('POST', '/api/v1/setup/enroll', { body: { token, username } });

export async function setupComplete(body: { token: string; enrollment_id: string; username: string; password: string; code: string }) {
	const r = await call<SignedIn>('POST', '/api/v1/setup/complete', { body });
	setCsrf(r.csrf);
	return r;
}

export const login = (username: string, password: string) =>
	call<{ two_factor_required: boolean; expires_in: number }>('POST', '/api/v1/auth/login', { body: { username, password } });

export async function twoFactor(body: { code: string } | { recovery_code: string } | { passkey: import('./passkey').PasskeyAssertion }) {
	const r = await call<SignedIn>('POST', '/api/v1/auth/2fa', { body });
	setCsrf(r.csrf);
	return r;
}

// ---- joining by an invitation (plan 0039): the token travels in the body only ----

export const joinBegin = (token: string) => call<Enrollment & { username: string }>('POST', '/api/v1/join/begin', { body: { token } });

export async function joinComplete(body: { token: string; enrollment_id: string; password: string; code: string }) {
	const r = await call<SignedIn>('POST', '/api/v1/join/complete', { body });
	setCsrf(r.csrf);
	return r;
}

// A new login with a reset code (plan 0055): the same two steps.
export const resetBegin = (token: string) => call<Enrollment & { username: string }>('POST', '/api/v1/reset/begin', { body: { token } });

export async function resetComplete(body: { token: string; enrollment_id: string; password: string; code: string }) {
	const r = await call<SignedIn>('POST', '/api/v1/reset/complete', { body });
	setCsrf(r.csrf);
	return r;
}

// ---- passkeys (plan 0013): the panel domain only ---------------------------------

export const passkeyBegin = () => call<import('./passkey').PasskeyRequest>('POST', '/api/v1/auth/passkey/begin', { body: {} });
export const twoFactorPasskeyBegin = () => call<import('./passkey').PasskeyRequest>('POST', '/api/v1/auth/2fa/passkey/begin', { body: {} });
export async function passkeyLogin(assertion: import('./passkey').PasskeyAssertion) {
	const r = await call<SignedIn>('POST', '/api/v1/auth/passkey/login', { body: { assertion } });
	setCsrf(r.csrf);
	return r;
}

// ---- the signed-in account (Settings > Security) ------------------------------

/** The server's words when what was confirmed is not so any more (a 409 `…_changed`): the page reads again and asks again. */
export const changedSince = (e: unknown): string => (e instanceof ApiError && e.code.endsWith('_changed') ? e.message : '');

export class Cancelled extends Error {
	constructor() {
		super('cancelled');
		this.name = 'Cancelled';
	}
}

type AskStepUp = () => Promise<boolean>;
let askStepUp: AskStepUp | undefined;
/**
 * The pages with an action that asks for a code register the step-up dialog here; it resolves true once a fresh code was
 * accepted. Those change how one signs in, who administers, the panel's address or the backup passphrase (ADR 0052).
 * Elsewhere a 403 "mfa_required" is shown in the server's words.
 */
export function setStepUpHandler(fn: AskStepUp | undefined): AskStepUp | undefined {
	const before = askStepUp;
	askStepUp = fn;
	return before;
}

/** Runs fn; on 403 mfa_required asks for a fresh code and retries once. Throws Cancelled if declined. */
export async function withStepUp<T>(fn: () => Promise<T>): Promise<T> {
	// No code is asked for on a page that was left while the request ran.
	const here = () => location.pathname + new URLSearchParams(location.search).get('project');
	const at = here();
	try {
		return await fn();
	} catch (e) {
		if (!(e instanceof ApiError) || !e.needsStepUp || !askStepUp) throw e;
		if (here() !== at || !(await askStepUp())) throw new Cancelled();
		// The input was fixed when it was submitted: `fn` runs again, and its request sends those bytes.
		again = e.sent;
		try {
			return await fn();
		} finally {
			again = undefined;
		}
	}
}

/**
 * Sends a file as the body of a PUT (plan 0057). fetch tells nothing about how much was sent, so this is an
 * XMLHttpRequest. The server answers only after it has read the whole file once, which can take minutes.
 */
export function putFile(path: string, file: Blob, sent: (bytes: number) => void, signal: AbortSignal): Promise<void> {
	return new Promise((resolve, reject) => {
		// An abort that happened before is not told to a listener added now.
		if (signal.aborted) return reject(new Cancelled());
		const x = new XMLHttpRequest();
		const stop = () => x.abort();
		x.open('PUT', path);
		x.setRequestHeader('Accept', 'application/json');
		x.setRequestHeader('Content-Type', 'application/octet-stream');
		if (csrf) x.setRequestHeader('X-SD-CSRF', csrf);
		x.upload.onprogress = (e) => sent(e.loaded);
		x.onloadend = () => {
			signal.removeEventListener('abort', stop);
			if (x.status >= 200 && x.status < 300) return resolve();
			if (!x.status) return reject(signal.aborted ? new Cancelled() : new ApiError(0, 'network', NETWORK_MESSAGE));
			let env: { code?: string; message?: string } | undefined;
			try {
				env = (JSON.parse(x.responseText) as { error?: { code?: string; message?: string } }).error;
			} catch {
				/* not JSON */
			}
			reject(new ApiError(x.status, env?.code ?? 'error', env?.message ?? x.statusText));
		};
		signal.addEventListener('abort', stop);
		x.send(file);
	});
}

/** Step-up: a TOTP code extends the fresh-2FA window by 5 minutes. */
export const reauth = (code: string) => call<{ mfa_fresh_until?: string }>('POST', '/api/v1/auth/reauth', { body: { code } });

/** Signs out and forgets the CSRF token. It throws when the server did not confirm it: the session may then live on. */
export async function logout() {
	sessionEnded(true); // before the request: nothing is sent for this session from now on
	const end = () => call<unknown>('POST', '/api/v1/auth/logout');
	const mine = csrf;
	try {
		try {
			await end();
		} catch (e) {
			if (!(e instanceof ApiError && e.code === 'csrf')) throw e;
			// The cookie is that of a newer sign-in: its token is read, and that session is the one to end.
			await getSession();
			await end();
		}
	} catch (e) {
		if (!(e instanceof ApiError && e.status === 401)) {
			csrf = mine; // the page is still that of this person: nothing it sends may run in the newer session
			throw e;
		}
		// 401: there is no session any more
	}
	csrf = '';
}

export type SessionInfo = {
	username: string;
	public_id: string;
	recovery_codes_left: number;
	admin_created_at: string;
	admin_created_from: string;
};
export type SessionRow = { public_id: string; created_at: string; last_seen_at: string; ip_key: string; user_agent: string; current: boolean };
export type TokenRow = { id: number; name: string; prefix: string; scope: string; created_at: string; expires_at: string; last_used_at: string | null; revoked: boolean; can_propose?: boolean; log_projects?: string[]; upload_only?: boolean; upload_service?: string };
export type PanelCert = { fingerprint: string; created: string; not_after: string; renew_soon: boolean };
export type TokenCreated = { id: number; token: string; prefix: string; scope: string; expires_at: string };
