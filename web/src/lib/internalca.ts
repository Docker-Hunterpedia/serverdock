// The panel's authority for private names (plan 0046 G): the types, the sentences the plan
// fixes and small helpers shared by the Certificates page and a domain's pages. A leaf file
// with no runtime imports but types, so a plain node test can load it. Nothing here is secret.
import type { components } from './api-types';

type S = components['schemas'];
export type CA = S['InternalCaGetOutput']['cas'][number];
export type CAs = S['InternalCaGetOutput'];
export type CAConfirmed = S['InternalCaConfirmServerOutput'];

export const DEVICES_ONLY = 'Browsers accept these names only on devices where you installed the root. ServerDock cannot install it or see whether it is there.';
export const TRUST_WARNING = 'Installing the root means trusting this panel as it was when the CA was made. Nobody can check afterwards that the root’s key was really thrown away.';

/** "31 December 2031": the day, in words. */
export const longDate = (iso: string) => new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', year: 'numeric', timeZone: 'UTC' });

/** "31 December 2031, 10:05 UTC": when an enrollment was made, to tell two apart. */
export const longDateTime = (iso: string) => `${longDate(iso)}, ${new Date(iso).toISOString().slice(11, 16)} UTC`;

/** The third sentence, around the part the plan prints in bold. */
export const REVOKE_BEFORE = 'These certificates cannot be revoked. If this server was taken over, ';
export const REVOKE_BOLD = 'remove the root from every device';
export const validUntil = (notAfter: string) => `It is valid until ${longDate(notAfter)}.`;

/** Endings no public authority certifies (internal/domains). */
const PRIVATE = ['internal', 'home.arpa', 'lan', 'local'];
const under = (name: string, zone: string) => name === zone || name.endsWith(`.${zone}`);
export const privateName = (name: string) => PRIVATE.some((e) => name.endsWith(`.${e}`));
/** Whether an authority with these zones can sign for the name (never for a wildcard). */
export const zoneHolds = (zones: string[], name: string) => !name.startsWith('*.') && zones.some((z) => under(name, z));

/** The SHA-256 as devices show it: pairs, so that it can be compared and wraps on a phone. */
export const fingerprintPairs = (hex: string) => (hex.toUpperCase().match(/.{1,2}/g) ?? []).join(' ');

/** A file name for the root, from a name that may hold any printable character. */
export const rootFile = (name: string) => `${name.replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '') || 'internal-ca'}-root.crt`;

/** One zone per line, or separated by commas or spaces. */
export const parseZones = (text: string) => text.split(/[\s,]+/).filter(Boolean);

/** A header value holds bytes: a name outside ASCII goes as its UTF-8 bytes (SD-Confirm). */
export const headerBytes = (s: string) => String.fromCharCode(...new TextEncoder().encode(s));
