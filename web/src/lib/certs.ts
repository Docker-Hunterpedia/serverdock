// Stored certificates (plan 0027 D13): the types, the status words and the step-up text shared by the Certificates pages, the
// Add and Replace dialog and the domain's Certificate choice. A leaf file with no runtime imports, so a plain node test can
// load it. Never holds a private key: the key lives only in the dialog's own memory.
import type { components } from './api-types';
import type { IconName } from './mark';

type S = components['schemas'];
export type Cert = S['CertificatesListOutput']['certificates'][number];
export type CertInspect = S['CertificatesInspectOutput'];
export type CertSaved = S['CertificatesAddOutput'];

export const MAX_CHAIN = 32 * 1024;
export const MAX_KEY = 16 * 1024;
export const NAME_RE = /^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$/;

/** What the step-up dialog says it is for. A page sets it before an action that may ask. */
export const stepCtx = { why: '', verb: 'Confirm' };

export type CertStatus = { icon: IconName; text: string; tone: 'ok' | 'info' | 'warn' | 'error' };

/** A stored row whose dates could not be read: the server sends empty dates and 0 days. It is never counted as expired or expiring. */
export const isUnknown = (c: Pick<Cert, 'state'>) => (c.state as string) === 'unknown';
/** A certificate date for people: the day, or "unknown" when the server had none. */
export const dateOrUnknown = (iso: string) => (iso ? dateOnly(iso) : 'unknown');

/** The status of one stored certificate: always an icon plus words. */
export function certStatus(c: Pick<Cert, 'days_left' | 'state' | 'used_by'>): CertStatus {
	if (isUnknown(c)) return { icon: 'info', tone: 'info', text: 'Expiry date unknown' };
	if (c.state === 'expired' || c.days_left < 0) {
		const n = Math.abs(c.days_left);
		return { icon: 'error', tone: 'error', text: `Expired ${n === 0 ? 'today' : n === 1 ? '1 day ago' : `${n} days ago`}. Browsers reject it.` };
	}
	if (c.state === 'expiring' || c.days_left <= 30) return { icon: 'warn', tone: 'warn', text: `Expires in ${c.days_left === 1 ? '1 day' : `${c.days_left} days`}` };
	if (c.used_by.length === 0) return { icon: 'info', tone: 'info', text: 'Not used' };
	return { icon: 'ok', tone: 'ok', text: 'Valid' };
}

/** "No domain", "1 domain", "3 domains". */
export const usedByCount = (n: number) => (n === 0 ? 'No domain' : n === 1 ? '1 domain' : `${n} domains`);

/** The date part of an ISO time, "2041-11-27". */
export const dateOnly = (iso: string) => iso.slice(0, 10);

/** The certificate that needs attention first (an expired one, then the soonest to expire, among those in use). */
export function worstCert(list: Cert[]): Cert | undefined {
	const bad = list.filter((c) => !isUnknown(c) && c.used_by.length > 0 && (c.state === 'expired' || c.state === 'expiring' || c.days_left <= 30));
	return bad.sort((a, b) => a.days_left - b.days_left)[0];
}

/** A wildcard name such as "*.example.com" (one label). */
export const isWildcard = (san: string) => san.startsWith('*.');

/** The domains of `used` that a new chain's covers list leaves out: what a Replace would refuse. */
export const dropped = (used: string[], covers: string[]) => used.filter((d) => !covers.includes(d));
