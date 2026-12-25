// Alerts on this browser (plan 0047, 47-E). The service worker is registered only when somebody switches them on.
import type { components } from './api-types';
import { runAction, withStepUp } from './api';

export type Devices = components['schemas']['PushDevicesOutput'];
export type Device = NonNullable<Devices['devices']>[number];
export type Confirmed = components['schemas']['PushConfirmOutput'];

/** Why this browser can or cannot be switched on. */
export type Support = 'possible' | 'blocked' | 'certificate' | 'homescreen' | 'unsupported';

export function support(): Support {
	// An iPhone or iPad has push only for a web app on the Home Screen (an iPad says it is a Mac).
	const apple = /iPhone|iPad|iPod/.test(navigator.userAgent) || (/Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1);
	if (apple && !matchMedia('(display-mode: standalone)').matches) return 'homescreen';
	if (!window.isSecureContext) return 'certificate';
	if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) return 'unsupported';
	return Notification.permission === 'denied' ? 'blocked' : 'possible';
}

export class Blocked extends Error {}
export class NeedsCertificate extends Error {}

async function current(): Promise<PushSubscription | null> {
	if (!('serviceWorker' in navigator) || !('PushManager' in window)) return null;
	const registration = await navigator.serviceWorker.getRegistration('/');
	return (await registration?.pushManager.getSubscription()) ?? null;
}

let asked: Promise<Confirmed | undefined> | undefined;

/** Says which subscription this browser holds; the server then ties it to this session, or deletes another person's.
 *  Nothing when the browser holds none. Asked once, until the shell goes (a sign-out); fresh asks again. */
export function confirmThisBrowser(fresh = false): Promise<Confirmed | undefined> {
	if (fresh || !asked) {
		asked = confirm();
		asked.catch(() => (asked = undefined));
	}
	return asked;
}

/** The next caller asks the server again: somebody else may sign in. */
export function forgetConfirmation(): void {
	asked = undefined;
}

async function confirm(): Promise<Confirmed | undefined> {
	const subscription = await current();
	if (!subscription) return undefined;
	return runAction<Confirmed>('push.confirm', { endpoint: subscription.endpoint });
}

const bytes = (base64url: string) => Uint8Array.from(atob(base64url.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
const sameKey = (a: ArrayBuffer | null, b: Uint8Array) => !!a && a.byteLength === b.length && new Uint8Array(a).every((x, i) => x === b[i]);

/** Asks the browser and then the server. Call it from the click: Safari asks for permission only then. */
export async function switchOn(publicKey: string, label: string, showNames: boolean): Promise<string> {
	if ((await Notification.requestPermission()) !== 'granted') throw new Blocked();
	try {
		await navigator.serviceWorker.register('/sw.js');
	} catch (e) {
		if (e instanceof DOMException && e.name === 'SecurityError') throw new NeedsCertificate();
		throw e;
	}
	const registration = await navigator.serviceWorker.ready;
	const key = bytes(publicKey);
	let subscription = await registration.pushManager.getSubscription();
	// Made with the key of before a reset or a restore: it could never be sent to.
	if (subscription && !sameKey(subscription.options.applicationServerKey, key)) {
		await subscription.unsubscribe();
		subscription = null;
	}
	const fresh = !subscription;
	subscription ??= await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
	const { endpoint, keys } = subscription.toJSON();
	try {
		const out = await withStepUp(
			() => runAction<{ id: string }>('push.subscribe', { label, show_names: showNames, subscription: { endpoint: endpoint!, p256dh: keys!.p256dh, auth: keys!.auth } }),
			'to send alerts to this device',
			'Switch on'
		);
		asked = undefined;
		return out.id;
	} catch (e) {
		// Whatever went wrong: a kept one would later read as "removed". One the server did
		// store is answered 410 by the push service and goes.
		if (fresh) await subscription.unsubscribe().catch(() => {}); // the first failure is the one to show
		throw e;
	}
}

/** This browser stops receiving; used when its own device is removed. */
export async function forgetThisBrowser(): Promise<void> {
	asked = undefined;
	await (await current())?.unsubscribe();
}

export const PROVIDERS: Record<string, string> = { google: 'Google', apple: 'Apple', mozilla: 'Mozilla', microsoft: 'Microsoft' };

const ERRORS: Record<string, string> = {
	unreachable: 'the push service did not answer',
	refused: 'the push service refused the message',
	busy: 'the push service was busy',
	rejected_key: "the push service refused this server's signature. Check that the server's clock is right"
};
export const errorWords = (code: string) => ERRORS[code] ?? code;

/** A first name for this device; the person can change it before switching on. */
export function guessLabel(): string {
	const ua = navigator.userAgent;
	const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser';
	const system = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android' : /Windows/.test(ua) ? 'Windows' : /Macintosh/.test(ua) ? 'Mac' : /Linux/.test(ua) ? 'Linux' : '';
	return system ? `${browser} on ${system}` : browser;
}
