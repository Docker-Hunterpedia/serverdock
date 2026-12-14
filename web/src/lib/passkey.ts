// Passkeys in the browser (plan 0013). The server does every check; this file only
// turns the server's options into WebAuthn calls and the results into base64url
// fields. Nothing here logs or keeps a response.

import { ApiError } from './api';

export type PasskeyCreation = {
	challenge: string;
	rp_id: string;
	user_handle: string;
	user_name: string;
	exclude_credentials: string[];
	timeout_ms: number;
};
export type PasskeyRequest = { challenge: string; rp_id: string; allow_credentials: string[]; timeout_ms: number };
export type PasskeyRegistration = {
	credential_id: string;
	client_data_json: string;
	/** Set with public_key and algorithm when the browser parses the response itself. */
	authenticator_data?: string;
	public_key?: string;
	algorithm?: number;
	/** Set instead of those three when it does not (passkey providers that run as browser extensions); the server reads it. */
	attestation_object?: string;
	transports?: string[];
};
export type PasskeyAssertion = {
	credential_id: string;
	client_data_json: string;
	authenticator_data: string;
	signature: string;
	user_handle?: string;
};
export type PasskeyRow = {
	id: number;
	name: string;
	credential_hint: string;
	transports: string[];
	backup_eligible: boolean;
	rp_id: string;
	usable_here: boolean;
	created_at: string;
	last_used_at?: string;
};

/** True when this browser can use passkeys at all (a secure context with WebAuthn). */
export function passkeySupported(): boolean {
	return typeof window !== 'undefined' && window.isSecureContext && typeof window.PublicKeyCredential === 'function';
}

function b64url(buf: ArrayBuffer | null): string {
	if (!buf) return '';
	const bytes = new Uint8Array(buf);
	let s = '';
	for (const b of bytes) s += String.fromCharCode(b);
	return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function fromB64url(s: string): ArrayBuffer {
	const pad = s.length % 4 === 0 ? '' : '='.repeat(4 - (s.length % 4));
	const bin = atob(s.replace(/-/g, '+').replace(/_/g, '/') + pad);
	const out = new Uint8Array(bin.length);
	for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
	return out.buffer;
}

/** Thrown when the passkey request ended without an answer: Cancel, the person closing the browser's dialog, or a timeout. Not an error to report loudly. */
export class PasskeyCancelled extends Error {
	/** True when the page's own Cancel ended it; false when the browser did (the person closed its sheet, or it timed out). */
	readonly ours: boolean;
	constructor(ours = false) {
		ours;
		super('The passkey request was cancelled.');
		this.ours = ours;
		this.name = 'PasskeyCancelled';
	}
}

function browserError(e: unknown): never {
	if (e instanceof DOMException && (e.name === 'NotAllowedError' || e.name === 'AbortError')) throw new PasskeyCancelled();
	if (e instanceof DOMException && e.name === 'InvalidStateError') throw new ApiError(409, 'passkey_duplicate', 'This device already has a passkey for this account.');
	if (e instanceof DOMException && e.name === 'SecurityError') throw new ApiError(409, 'passkey_unavailable', 'Passkeys work only on the panel’s domain with a trusted certificate.');
	throw new ApiError(0, 'passkey_browser', 'This browser could not use a passkey. Try another browser, or sign in with your authenticator app.');
}

/** Runs navigator.credentials.create for the server's options. */
export async function createPasskey(o: PasskeyCreation): Promise<PasskeyRegistration> {
	let cred: PublicKeyCredential | null;
	try {
		cred = (await navigator.credentials.create({
			publicKey: {
				challenge: fromB64url(o.challenge),
				rp: { id: o.rp_id, name: 'ServerDock' },
				user: { id: fromB64url(o.user_handle), name: o.user_name, displayName: o.user_name },
				pubKeyCredParams: [
					{ type: 'public-key', alg: -7 },
					{ type: 'public-key', alg: -8 },
					{ type: 'public-key', alg: -257 }
				],
				excludeCredentials: o.exclude_credentials.map((id) => ({ type: 'public-key', id: fromB64url(id) })),
				authenticatorSelection: { residentKey: 'required', requireResidentKey: true, userVerification: 'required' },
				attestation: 'none',
				timeout: o.timeout_ms
			}
		})) as PublicKeyCredential | null;
	} catch (e) {
		browserError(e);
	}
	if (!cred) throw new PasskeyCancelled();
	const r = cred.response as AuthenticatorAttestationResponse;
	const transports = (typeof r.getTransports === 'function' ? r.getTransports() : null) ?? [];
	const base = { credential_id: b64url(cred.rawId), client_data_json: b64url(r.clientDataJSON), transports };
	// Browsers parse the response for us. Extension-based passkey providers often implement none of these getters, so
	// then the attestation object goes to the server, which extracts the same two values and checks them all the same.
	const spki = typeof r.getPublicKey === 'function' ? r.getPublicKey() : null;
	const ad = typeof r.getAuthenticatorData === 'function' ? r.getAuthenticatorData() : null;
	const alg = typeof r.getPublicKeyAlgorithm === 'function' ? r.getPublicKeyAlgorithm() : null;
	if (spki && ad && typeof alg === 'number') {
		return { ...base, authenticator_data: b64url(ad), public_key: b64url(spki), algorithm: alg };
	}
	if (!r.attestationObject || r.attestationObject.byteLength === 0) {
		throw new ApiError(0, 'passkey_browser', 'This passkey provider gave no usable response. Try another provider or browser.');
	}
	return { ...base, attestation_object: b64url(r.attestationObject) };
}

/**
 * Runs navigator.credentials.get for the server's request. `signal` ends the browser's ceremony (the page's Cancel calls
 * abort() with no reason, so the browser rejects with an AbortError); whatever the rejection, an aborted signal is a cancel.
 */
export async function getPasskey(o: PasskeyRequest, userVerification: UserVerificationRequirement, signal?: AbortSignal): Promise<PasskeyAssertion> {
	let cred: PublicKeyCredential | null;
	try {
		cred = (await navigator.credentials.get({
			publicKey: {
				challenge: fromB64url(o.challenge),
				rpId: o.rp_id,
				allowCredentials: o.allow_credentials.map((id) => ({ type: 'public-key', id: fromB64url(id) })),
				userVerification,
				timeout: o.timeout_ms
			},
			signal
		})) as PublicKeyCredential | null;
	} catch (e) {
		if (signal?.aborted) throw new PasskeyCancelled(true);
		browserError(e);
	}
	if (signal?.aborted) throw new PasskeyCancelled(true);
	if (!cred) throw new PasskeyCancelled();
	const r = cred.response as AuthenticatorAssertionResponse;
	const out: PasskeyAssertion = {
		credential_id: b64url(cred.rawId),
		client_data_json: b64url(r.clientDataJSON),
		authenticator_data: b64url(r.authenticatorData),
		signature: b64url(r.signature)
	};
	if (r.userHandle) out.user_handle = b64url(r.userHandle);
	return out;
}
